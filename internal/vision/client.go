package vision

import (
	"context"
	"fmt"

	"computer-use/internal/action"
	"computer-use/internal/x11"
)

// StepHistory summarizes a past step for sliding-window VLM memory.
type StepHistory struct {
	Step    int           `json:"step"`
	Thought string        `json:"thought,omitempty"`
	Action  action.Action `json:"action"`
	Outcome string        `json:"outcome"` // changed | unchanged | still_changing | blocked
	Note    string        `json:"note,omitempty"`
}

// DecisionRequest carries all context needed for the VLM to choose the next action.
type DecisionRequest struct {
	Task        string
	Step        int
	MaxSteps    int
	History     []StepHistory
	Hint        string
	Window      x11.WindowInfo
	Monitor     x11.Monitor
	ImageBytes  []byte
	ImageFormat string // "jpeg" or "png"
	ImageWidth  int
	ImageHeight int
}

// Usage captures token consumption returned by the model API.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens,omitempty"`
	CompletionTokens int `json:"completion_tokens,omitempty"`
	TotalTokens      int `json:"total_tokens,omitempty"`
}

// DecisionResponse wraps the parsed Action and call diagnostics.
type DecisionResponse struct {
	Action    action.Action
	RawText   string
	Usage     Usage
	LatencyMs int64
}

// Client abstracts cloud/local VLM decision backends as well as scripted mocks.
type Client interface {
	NextAction(ctx context.Context, req DecisionRequest) (DecisionResponse, error)
}

// ScriptedClient replays a fixed slice of Actions (useful for M1 smoke runs and tests).
type ScriptedClient struct {
	Actions []action.Action
	idx     int
}

// NewScriptedClient returns a Client that yields actions in order, ending with ActDone.
func NewScriptedClient(actions ...action.Action) *ScriptedClient {
	return &ScriptedClient{Actions: actions}
}

func (s *ScriptedClient) NextAction(ctx context.Context, req DecisionRequest) (DecisionResponse, error) {
	if err := ctx.Err(); err != nil {
		return DecisionResponse{}, err
	}
	if s.idx >= len(s.Actions) {
		return DecisionResponse{
			Action: action.Action{
				Type:    action.ActDone,
				Thought: "scripted sequence finished",
				Reason:  "all scripted actions completed",
			},
		}, nil
	}
	act := s.Actions[s.idx]
	s.idx++
	if err := act.Normalize(); err != nil {
		return DecisionResponse{}, fmt.Errorf("scripted action #%d invalid: %w", s.idx, err)
	}
	if err := act.Validate(); err != nil {
		return DecisionResponse{}, fmt.Errorf("scripted action #%d invalid: %w", s.idx, err)
	}
	return DecisionResponse{Action: act}, nil
}
