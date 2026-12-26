package mcpserver

import (
	"context"
	"sync"
)

// Status values returned in actionPayload.Status / sequencePayload.Status and
// sequenceStepResult.Status. Keep this list in sync with docs/dev/reference.md.
const (
	statusOK                = "ok"
	statusBlocked           = "blocked"
	statusNeedsConfirmation = "needs_confirmation"
	statusLoopGuard         = "loop_guard"
	statusNotFound          = "not_found"
	statusAmbiguous         = "ambiguous"
	statusStaleTarget       = "stale_target"
	statusFocusMismatch     = "focus_mismatch"
	statusUnchanged         = "unchanged"
	statusUserTakeover      = "user_takeover"
	statusHalted            = "halted"
	statusError             = "error"
)

// Outcome values that describe how an executed action settled.
const (
	outcomeChanged   = "changed"
	outcomeUnchanged = "unchanged"
	outcomeTimeout   = "timeout"
	outcomeTakeover  = "takeover"
	outcomeMatched   = "matched"
	outcomeWaited    = "waited"
)

// targetStore holds the Set-of-Mark targets captured by the most recent state,
// zoom, click_near, or nearby-target scan. Access is guarded by Server.execSem.
type targetStore struct {
	targets map[int]cachedTarget
}

func (m *targetStore) SetAll(targets map[int]cachedTarget) { m.targets = targets }

func (m *targetStore) Get(id int) (cachedTarget, bool) {
	cm, ok := m.targets[id]
	return cm, ok
}

// loopGuard tracks repeated ineffective actions to stop the model from looping.
// All methods must be called while Server.execSem is held.
type loopGuard struct {
	consecutiveUnchanged int
	lastUnchangedSig     string
	sameUnchangedCount   int
}

// Blocking reports whether the same action signature has already failed to
// change the screen enough times to block another attempt.
func (g *loopGuard) Blocking(sig string) (int, bool) {
	return g.sameUnchangedCount, sig == g.lastUnchangedSig && g.sameUnchangedCount >= 4
}

// RecordUnchanged increments counters for a no-op action with the given signature.
func (g *loopGuard) RecordUnchanged(sig string) {
	g.consecutiveUnchanged++
	if sig == g.lastUnchangedSig {
		g.sameUnchangedCount++
	} else {
		g.lastUnchangedSig = sig
		g.sameUnchangedCount = 1
	}
}

// Reset clears the loop counters after any visible change or successful wait.
func (g *loopGuard) Reset() {
	g.consecutiveUnchanged = 0
	g.lastUnchangedSig = ""
	g.sameUnchangedCount = 0
}

// haltLatch owns the emergency-stop state, reason, and the cancel func of any
// in-flight action. All access goes through its methods so handlers never lock
// or inspect fields directly.
type haltLatch struct {
	mu           sync.Mutex
	halted       bool
	reason       string
	activeCancel context.CancelCauseFunc
}

// Trigger latches the stop (keeping the first reason) and returns the cancel
// func registered for the in-flight action, if any.
func (h *haltLatch) Trigger(reason string) context.CancelCauseFunc {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.halted {
		h.halted = true
		h.reason = reason
	}
	return h.activeCancel
}

func (h *haltLatch) Status() (bool, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.halted, h.reason
}

// Attach registers a cancel func for an in-flight action. If the latch is
// already halted it returns halted=true and does not register the cancel.
func (h *haltLatch) Attach(cancel context.CancelCauseFunc) (bool, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.halted {
		return true, h.reason
	}
	h.activeCancel = cancel
	return false, ""
}

// ClearCancel releases the in-flight action registration.
func (h *haltLatch) ClearCancel() {
	h.mu.Lock()
	h.activeCancel = nil
	h.mu.Unlock()
}
