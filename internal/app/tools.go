package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/Seraf-seraf/yanineko/internal/domain"
)

var ErrInvalidToolCall = errors.New("invalid tool call")

// ToolRejection is a safe, user-facing refusal chosen by the application.
type ToolRejection string

func (r ToolRejection) Error() string { return string(r) }

type Tool struct {
	Propose  func(context.Context, Claim, domain.ToolCall, []string) error
	Spec     domain.ToolSpec
	MaxCalls int
	Read     func(context.Context, int64, domain.ToolCall) (domain.ToolOutput, error)
}

// Turn holds budgets for one model invocation and its follow-up reads.
type Turn struct {
	facts    []string
	updateID int64
	tools    []Tool
	calls    map[string]int
}

func NewTurn(updateID int64, tools []Tool) *Turn {
	return &Turn{updateID: updateID, tools: tools, calls: make(map[string]int)}
}

func (t *Turn) Specs() []domain.ToolSpec {
	var available []domain.ToolSpec
	for _, tool := range t.tools {
		if t.calls[tool.Spec.Name] < tool.MaxCalls {
			available = append(available, tool.Spec)
		}
	}
	return available
}

func (t *Turn) Read(ctx context.Context, call domain.ToolCall) (domain.ToolOutput, error) {
	for _, tool := range t.tools {
		if tool.Spec.Name == call.Name && tool.Read != nil && !tool.Spec.Proposal && t.calls[call.Name] < tool.MaxCalls {
			t.calls[call.Name]++
			out, err := tool.Read(ctx, t.updateID, call)
			if err == nil {
				t.facts = append(t.facts, out.FactIDs...)
			}
			return out, err
		}
	}
	return domain.ToolOutput{}, ErrInvalidToolCall
}

func decodeArguments(raw string, target any) error {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return ErrInvalidToolCall
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return ErrInvalidToolCall
	}
	return nil
}

// Persist the effective permission, including feature flags, before Begin.
// Re-check the current registry on resume so disabling a tool takes effect.
func canPropose(in domain.Incoming, tools []Tool) bool {
	if !in.AllowProposals || in.Author == nil || in.Author.ID <= 0 || len(in.Images) > 0 || in.MediaUnavailable {
		return false
	}
	for _, tool := range tools {
		if tool.Spec.Proposal && tool.Propose != nil && (in.RequestedTool == "" || in.RequestedTool == tool.Spec.Name) {
			return true
		}
	}
	return false
}

func turnFor(in domain.Incoming, tools []Tool) *Turn {
	var allowed []Tool
	for _, tool := range tools {
		if tool.Spec.Proposal && (!in.AllowProposals || in.RequestedTool != "" && in.RequestedTool != tool.Spec.Name) {
			continue
		}
		allowed = append(allowed, tool)
	}
	return NewTurn(in.UpdateID, allowed)
}

func (t *Turn) proposal(name string) *Tool {
	for i := range t.tools {
		tool := &t.tools[i]
		if tool.Spec.Proposal && tool.Spec.Name == name && tool.Propose != nil {
			return tool
		}
	}
	return nil
}

func (t *Turn) commit(ctx context.Context, claim Claim, call domain.ToolCall) error {
	tool := t.proposal(call.Name)
	if tool == nil || t.calls[call.Name] >= tool.MaxCalls {
		return ErrInvalidToolCall
	}
	t.calls[call.Name]++
	return tool.Propose(ctx, claim, call, t.facts)
}
