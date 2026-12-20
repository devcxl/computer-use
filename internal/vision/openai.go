package vision

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"computer-use/internal/action"
)

// OpenAIConfig configures the cloud/OpenAI-compatible Chat Completions VLM client.
type OpenAIConfig struct {
	BaseURL     string
	APIKey      string
	Model       string
	CoordScale  action.CoordScale // normalized_1 (default), grid_1000, or pixel
	Timeout     time.Duration     // default 30s
	MaxRetries  int               // default 2
	Temperature float64           // default 0
	MaxTokens   int               // default 512
}

// OpenAIClient talks to any OpenAI-compatible multimodal Chat Completions endpoint using net/http.
type OpenAIClient struct {
	cfg              OpenAIConfig
	httpClient       *http.Client
	disableJSONMode  atomic.Bool
	retryBaseBackoff time.Duration
}

// NewOpenAIClient creates a validated OpenAIClient.
func NewOpenAIClient(cfg OpenAIConfig) (*OpenAIClient, error) {
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if cfg.BaseURL == "" {
		return nil, fmt.Errorf("CU_BASE_URL is required")
	}
	if strings.TrimSpace(cfg.Model) == "" {
		return nil, fmt.Errorf("CU_MODEL is required")
	}
	if cfg.CoordScale == "" {
		cfg.CoordScale = action.ScaleNormalized1
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 30 * time.Second
	}
	if cfg.MaxRetries < 0 {
		cfg.MaxRetries = 0
	} else if cfg.MaxRetries == 0 {
		cfg.MaxRetries = 2
	}
	if cfg.MaxTokens <= 0 {
		cfg.MaxTokens = 512
	}
	return &OpenAIClient{
		cfg: cfg,
		httpClient: &http.Client{
			Timeout: cfg.Timeout,
		},
		retryBaseBackoff: 500 * time.Millisecond,
	}, nil
}

type chatRequest struct {
	Model          string          `json:"model"`
	Messages       []chatMessage   `json:"messages"`
	Temperature    float64         `json:"temperature"`
	MaxTokens      int             `json:"max_tokens,omitempty"`
	ResponseFormat *responseFormat `json:"response_format,omitempty"`
}

type responseFormat struct {
	Type string `json:"type"`
}

type chatMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type contentPart struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	ImageURL *imageURL `json:"image_url,omitempty"`
}

type imageURL struct {
	URL string `json:"url"`
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Usage Usage `json:"usage"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error,omitempty"`
}

type apiStatusError struct {
	StatusCode int
	Body       string
}

func (e *apiStatusError) Error() string {
	return fmt.Sprintf("vlm api status %d: %s", e.StatusCode, e.Body)
}

func (c *OpenAIClient) NextAction(ctx context.Context, req DecisionRequest) (DecisionResponse, error) {
	start := time.Now()
	messages := c.buildMessages(req)

	raw, usage, err := c.callWithRetry(ctx, messages)
	if err != nil {
		return DecisionResponse{}, err
	}

	act, parseErr := action.ParseJSON(raw, c.cfg.CoordScale, req.ImageWidth, req.ImageHeight)
	if parseErr == nil {
		return DecisionResponse{
			Action:    act,
			RawText:   raw,
			Usage:     usage,
			LatencyMs: time.Since(start).Milliseconds(),
		}, nil
	}

	// Retry once on malformed JSON by feeding back the exact parser error.
	repairMsgs := append(messages,
		chatMessage{Role: "assistant", Content: raw},
		chatMessage{
			Role:    "user",
			Content: fmt.Sprintf("Your previous output could not be parsed (%v). Return ONLY one valid JSON object matching the Action schema.", parseErr),
		},
	)
	raw2, usage2, err2 := c.callWithRetry(ctx, repairMsgs)
	if err2 != nil && ctx.Err() != nil {
		// Never swallow cancellation or emergency stop during JSON repair.
		return DecisionResponse{}, err2
	}
	totalUsage := Usage{
		PromptTokens:     usage.PromptTokens + usage2.PromptTokens,
		CompletionTokens: usage.CompletionTokens + usage2.CompletionTokens,
		TotalTokens:      usage.TotalTokens + usage2.TotalTokens,
	}
	if err2 == nil {
		if act2, errParse2 := action.ParseJSON(raw2, c.cfg.CoordScale, req.ImageWidth, req.ImageHeight); errParse2 == nil {
			return DecisionResponse{
				Action:    act2,
				RawText:   raw2,
				Usage:     totalUsage,
				LatencyMs: time.Since(start).Milliseconds(),
			}, nil
		} else {
			parseErr = errParse2
			raw = raw2
		}
	}

	// Degrade safely to a fail action rather than crashing the loop.
	return DecisionResponse{
		Action: action.Action{
			Type:    action.ActFail,
			Thought: "model output repeatedly invalid",
			Reason:  fmt.Sprintf("invalid action json after retry: %v", parseErr),
		},
		RawText:   raw,
		Usage:     totalUsage,
		LatencyMs: time.Since(start).Milliseconds(),
	}, nil
}

func (c *OpenAIClient) buildMessages(req DecisionRequest) []chatMessage {
	coordDesc := "normalized floats in [0.0, 1.0] relative to the screenshot"
	switch c.cfg.CoordScale {
	case action.ScaleGrid1000:
		coordDesc = "integers in [0, 1000] relative to the screenshot"
	case action.ScalePixel:
		coordDesc = fmt.Sprintf("pixel coordinates in [0..%d, 0..%d] matching the screenshot size", req.ImageWidth, req.ImageHeight)
	}

	sysPrompt := fmt.Sprintf(`You are a desktop GUI automation agent controlling an Xfce Linux desktop.
Output ONLY a single JSON object (no markdown prose) describing the NEXT atomic action.

Action JSON schema:
{
  "type": "click" | "double_click" | "right_click" | "drag" | "scroll" | "key" | "type" | "wait" | "done" | "fail",
  "x": number, "y": number,             // required for click/double_click/right_click/drag/scroll; %s
  "end_x": number, "end_y": number,     // required for drag only
  "dx": int, "dy": int,                 // required for scroll (dy>0 scrolls down, dy<0 scrolls up; dx>0 right, dx<0 left)
  "text": string,                       // required for type
  "key": string,                        // required for key; lowercase canonical combo e.g. "ctrl+c", "ctrl+shift+v", "enter", "esc", "tab", "page_down"
  "duration_ms": int,                   // optional for wait (default 1000, max 10000)
  "thought": string,                    // concise note of current progress and plan
  "reason": string                      // short justification for audit log
}

Rules:
- Emit exactly ONE action per turn.
- Canonical modifiers: ctrl, shift, alt, super. Function keys: enter, esc, tab, backspace, delete, space, up, down, left, right, home, end, page_up, page_down, f1..f12.
- If the goal is achieved, return {"type":"done", "thought":"...", "reason":"..."}.
- If blocked or impossible, return {"type":"fail", "thought":"...", "reason":"..."}.`, coordDesc)

	var ub strings.Builder
	fmt.Fprintf(&ub, "Task: %s\n", req.Task)
	fmt.Fprintf(&ub, "Step: %d/%d\n", req.Step, req.MaxSteps)
	fmt.Fprintf(&ub, "Active window: title=%q wm_class=%q\n", req.Window.Title, req.Window.WMClass)
	fmt.Fprintf(&ub, "Display: %dx%d (encoded screenshot: %dx%d)\n",
		req.Monitor.Width, req.Monitor.Height, req.ImageWidth, req.ImageHeight)

	if len(req.History) > 0 {
		ub.WriteString("\nRecent trajectory:\n")
		for _, h := range req.History {
			fmt.Fprintf(&ub, "- step %d: action=%s outcome=%s", h.Step, h.Action.Signature(), h.Outcome)
			if h.Thought != "" {
				fmt.Fprintf(&ub, " thought=%q", h.Thought)
			}
			if h.Note != "" {
				fmt.Fprintf(&ub, " note=%q", h.Note)
			}
			ub.WriteByte('\n')
		}
	}

	if req.Hint != "" {
		fmt.Fprintf(&ub, "\nIMPORTANT HINT: %s\n", req.Hint)
	}

	mime := "image/jpeg"
	if req.ImageFormat == "png" {
		mime = "image/png"
	}
	dataURI := "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(req.ImageBytes)

	return []chatMessage{
		{Role: "system", Content: sysPrompt},
		{
			Role: "user",
			Content: []contentPart{
				{Type: "text", Text: ub.String()},
				{Type: "image_url", ImageURL: &imageURL{URL: dataURI}},
			},
		},
	}
}

func (c *OpenAIClient) callWithRetry(ctx context.Context, messages []chatMessage) (string, Usage, error) {
	var lastErr error
	for attempt := 0; attempt <= c.cfg.MaxRetries; attempt++ {
		if attempt > 0 {
			backoff := c.retryBaseBackoff << uint(attempt-1)
			t := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				t.Stop()
				return "", Usage{}, ctx.Err()
			case <-t.C:
			}
		}

		useJSONMode := !c.disableJSONMode.Load()
		content, usage, err := c.doChatRequest(ctx, messages, useJSONMode)
		if err == nil {
			return content, usage, nil
		}

		// Auto-fallback if endpoint rejects response_format=json_object.
		var statusErr *apiStatusError
		if useJSONMode && errors.As(err, &statusErr) && (statusErr.StatusCode == http.StatusBadRequest || statusErr.StatusCode == http.StatusUnprocessableEntity) {
			low := strings.ToLower(statusErr.Body)
			if strings.Contains(low, "response_format") || strings.Contains(low, "json_object") {
				c.disableJSONMode.Store(true)
				content, usage, err = c.doChatRequest(ctx, messages, false)
				if err == nil {
					return content, usage, nil
				}
			}
		}

		lastErr = err
		if ctx.Err() != nil {
			return "", Usage{}, ctx.Err()
		}
		if errors.As(err, &statusErr) && statusErr.StatusCode >= 400 && statusErr.StatusCode < 500 && statusErr.StatusCode != http.StatusTooManyRequests {
			// Non-retryable 4xx error.
			return "", Usage{}, err
		}
	}
	return "", Usage{}, lastErr
}

func (c *OpenAIClient) doChatRequest(ctx context.Context, messages []chatMessage, jsonMode bool) (string, Usage, error) {
	payload := chatRequest{
		Model:       c.cfg.Model,
		Messages:    messages,
		Temperature: c.cfg.Temperature,
		MaxTokens:   c.cfg.MaxTokens,
	}
	if jsonMode {
		payload.ResponseFormat = &responseFormat{Type: "json_object"}
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return "", Usage{}, fmt.Errorf("marshal chat request: %w", err)
	}

	endpoint := c.cfg.BaseURL
	if !strings.HasSuffix(endpoint, "/chat/completions") {
		endpoint += "/chat/completions"
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", Usage{}, fmt.Errorf("build http request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.cfg.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	}

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return "", Usage{}, fmt.Errorf("http post %s: %w", endpoint, err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", Usage{}, fmt.Errorf("read response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", Usage{}, &apiStatusError{
			StatusCode: resp.StatusCode,
			Body:       strings.TrimSpace(string(respBody)),
		}
	}

	var parsed chatResponse
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return "", Usage{}, fmt.Errorf("decode chat response: %w", err)
	}
	if parsed.Error != nil {
		return "", Usage{}, fmt.Errorf("vlm api error: %s", parsed.Error.Message)
	}
	if len(parsed.Choices) == 0 {
		return "", Usage{}, fmt.Errorf("vlm api returned empty choices")
	}
	return parsed.Choices[0].Message.Content, parsed.Usage, nil
}
