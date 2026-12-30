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

type Tool struct {
	Spec     domain.ToolSpec
	MaxCalls int
	Read     func(context.Context, int64, domain.ToolCall) (domain.ToolOutput, error)
}

// Turn holds budgets for one model invocation and its follow-up reads.
type Turn struct {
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
			return tool.Read(ctx, t.updateID, call)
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
