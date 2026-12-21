// Package locate contains pure text matching over normalized items: no OCR, image,
// X11, or accessibility dependencies. Both ocr and a11y provide items into it.
package locate

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode"
)

// Box represents a bounding box in pixels relative to the source image.
type Box struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

// Item represents one candidate text span (from OCR or an accessibility label).
type Item struct {
	Text  string  `json:"text"`
	Score float64 `json:"score"`
	Box   Box     `json:"box"`
}

const (
	MatchExact    = "exact"
	MatchContains = "contains"
)

// Query describes a text lookup against OCR items.
type Query struct {
	Text       string
	MatchMode  string // exact | contains (default contains)
	Region     string // "" | top | bottom | left | right | center
	Occurrence *int   // nil = require unambiguous best match; 0 = first, -1 = last, etc.
}

// Candidate represents one matched OCR span with its interpolated target center.
type Candidate struct {
	Item      Item `json:"item"`
	CenterX   int  `json:"center_x"`
	CenterY   int  `json:"center_y"`
	MatchRank int  `json:"match_rank"` // 2 = exact, 1 = contains
	TextLen   int  `json:"-"`
}

// AmbiguousError is returned when multiple equally ranked candidates match and Occurrence is nil.
type AmbiguousError struct {
	QueryText  string
	Candidates []Candidate
}

func (e *AmbiguousError) Error() string {
	return fmt.Sprintf("ambiguous text %q matched %d candidates; specify region or occurrence (0=first, -1=last)", e.QueryText, len(e.Candidates))
}

// NotFoundError is returned when no OCR item satisfies the query.
type NotFoundError struct {
	QueryText string
}

func (e *NotFoundError) Error() string {
	return fmt.Sprintf("text %q not found in OCR results", e.QueryText)
}

// NormalizeText converts full-width ASCII/spaces to half-width, lowercases, and collapses whitespace.
func NormalizeText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := false
	for _, r := range s {
		if r == 0x3000 { // full-width space
			r = ' '
		} else if r >= 0xFF01 && r <= 0xFF5E {
			r = r - 0xFF01 + 0x21
		}
		r = unicode.ToLower(r)
		if unicode.IsSpace(r) {
			if !lastSpace && b.Len() > 0 {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		lastSpace = false
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// Match searches items within an image of size (imgW, imgH) and returns the selected candidate.
// When a target is a substring inside a merged multi-button OCR line, CenterX is linearly
// interpolated by rune offset rather than blindly using the midpoint of the entire line.
func Match(items []Item, imgW, imgH int, q Query) (Candidate, []Candidate, error) {
	normQuery := NormalizeText(q.Text)
	if normQuery == "" {
		return Candidate{}, nil, fmt.Errorf("empty text query")
	}

	mode := strings.ToLower(strings.TrimSpace(q.MatchMode))
	if mode == "" {
		mode = MatchContains
	}
	if mode != MatchExact && mode != MatchContains {
		return Candidate{}, nil, fmt.Errorf("unsupported match_mode %q (want exact or contains)", q.MatchMode)
	}

	region := strings.ToLower(strings.TrimSpace(q.Region))
	switch region {
	case "", "top", "bottom", "left", "right", "center":
	default:
		return Candidate{}, nil, fmt.Errorf("unsupported region %q (want top, bottom, left, right, or center)", q.Region)
	}

	queryRunes := []rune(normQuery)
	var all []Candidate

	for _, it := range items {
		normItem := NormalizeText(it.Text)
		if normItem == "" {
			continue
		}
		itemRunes := []rune(normItem)

		rank := 0
		matchStart := 0
		matchLen := len(itemRunes)

		if normItem == normQuery {
			rank = 2
		} else if mode == MatchContains {
			if idx := indexRunes(itemRunes, queryRunes); idx >= 0 {
				rank = 1
				matchStart = idx
				matchLen = len(queryRunes)
			} else {
				// Retry with spaces stripped to tolerate OCR inserting spaces inside CJK words.
				compactItem := strings.ReplaceAll(normItem, " ", "")
				compactQuery := strings.ReplaceAll(normQuery, " ", "")
				if compactQuery != "" && compactItem == compactQuery {
					rank = 2
				} else if compactQuery != "" {
					cItemRunes := []rune(compactItem)
					cQueryRunes := []rune(compactQuery)
					if idx := indexRunes(cItemRunes, cQueryRunes); idx >= 0 {
						rank = 1
						itemRunes = cItemRunes
						matchStart = idx
						matchLen = len(cQueryRunes)
					}
				}
			}
		}

		if rank == 0 {
			continue
		}

		cx, cy := interpolatedCenter(it.Box, len(itemRunes), matchStart, matchLen)
		if !inRegion(cx, cy, imgW, imgH, region) {
			continue
		}

		all = append(all, Candidate{
			Item:      it,
			CenterX:   cx,
			CenterY:   cy,
			MatchRank: rank,
			TextLen:   len(itemRunes),
		})
	}

	if len(all) == 0 {
		return Candidate{}, nil, &NotFoundError{QueryText: q.Text}
	}

	// Sort by: higher MatchRank -> shorter containing text -> reading order (top-to-bottom, left-to-right).
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].MatchRank != all[j].MatchRank {
			return all[i].MatchRank > all[j].MatchRank
		}
		// Keep reading order among same-rank items; prefer tighter boxes only if clearly narrower.
		if absInt(all[i].CenterY-all[j].CenterY) > 12 {
			return all[i].CenterY < all[j].CenterY
		}
		return all[i].CenterX < all[j].CenterX
	})

	// Restrict selection pool to the highest achieved MatchRank (exact beats contains).
	bestRank := all[0].MatchRank
	var best []Candidate
	for _, c := range all {
		if c.MatchRank == bestRank {
			best = append(best, c)
		}
	}

	if q.Occurrence != nil {
		idx := *q.Occurrence
		if idx < 0 {
			idx = len(best) + idx
		}
		if idx < 0 || idx >= len(best) {
			return Candidate{}, best, fmt.Errorf("occurrence %d out of range for %d matched candidates", *q.Occurrence, len(best))
		}
		return best[idx], best, nil
	}

	if len(best) == 1 {
		return best[0], best, nil
	}

	// If one candidate is a much tighter match (e.g. exact-like short button vs long sentence),
	// still refuse to guess when multiple short candidates look identical.
	return Candidate{}, best, &AmbiguousError{
		QueryText:  q.Text,
		Candidates: best,
	}
}

func interpolatedCenter(box Box, totalRunes, matchStart, matchLen int) (int, int) {
	cy := box.Y + box.Height/2
	if totalRunes <= 0 || matchLen <= 0 || matchLen >= totalRunes {
		return box.X + box.Width/2, cy
	}
	frac := (float64(matchStart) + float64(matchLen)/2.0) / float64(totalRunes)
	if frac < 0.05 {
		frac = 0.05
	} else if frac > 0.95 {
		frac = 0.95
	}
	cx := box.X + int(math.Round(float64(box.Width)*frac))
	return cx, cy
}

func indexRunes(haystack, needle []rune) int {
	if len(needle) == 0 || len(needle) > len(haystack) {
		return -1
	}
	for i := 0; i <= len(haystack)-len(needle); i++ {
		matched := true
		for j := range needle {
			if haystack[i+j] != needle[j] {
				matched = false
				break
			}
		}
		if matched {
			return i
		}
	}
	return -1
}

func inRegion(cx, cy, imgW, imgH int, region string) bool {
	if region == "" || imgW <= 0 || imgH <= 0 {
		return true
	}
	nx := float64(cx) / float64(imgW)
	ny := float64(cy) / float64(imgH)
	switch region {
	case "top":
		return ny <= 0.40
	case "bottom":
		return ny >= 0.60
	case "left":
		return nx <= 0.45
	case "right":
		return nx >= 0.55
	case "center":
		return nx >= 0.20 && nx <= 0.80 && ny >= 0.20 && ny <= 0.80
	default:
		return true
	}
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
