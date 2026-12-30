package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Seraf-seraf/yanineko/internal/domain"
)

func TestMemoryToolChecksInputAndLimitsReadsPerTurn(t *testing.T) {
	var searched string
	memory := MemoryTool(func(_ context.Context, query string) (domain.ToolOutput, error) {
		searched = query
		return domain.ToolOutput{Text: `{"facts":[]}`}, nil
	})
	for _, args := range []string{`{"query":"явка","extra":true}`, `{"query":"ключи"} {}`, `{"query":"` + strings.Repeat("я", maxMemoryQueryRunes+1) + `"}`, strings.Repeat("x", maxMemoryArgumentsBytes+1)} {
		if _, err := memory.Read(t.Context(), 1, domain.ToolCall{Arguments: args}); !errors.Is(err, ErrInvalidToolCall) {
			t.Fatalf("invalid input: %v", err)
		}
	}
	if searched != "" {
		t.Fatal("invalid input reached the search")
	}
	query := strings.Repeat("я", 600)
	call := domain.ToolCall{Name: MemoryToolName, Arguments: `{"query":"` + query + `"}`}
	turn := NewTurn(1, []Tool{memory})
	for range maxMemorySearchCalls {
		if _, err := turn.Read(t.Context(), call); err != nil || searched != query {
			t.Fatalf("read: %v", err)
		}
	}
	if len(turn.Specs()) != 0 {
		t.Fatal("search still offered")
	}
	if _, err := turn.Read(t.Context(), call); !errors.Is(err, ErrInvalidToolCall) {
		t.Fatal("over budget")
	}
	if len(NewTurn(2, []Tool{memory}).Specs()) != 1 {
		t.Fatal("another turn inherited spent budget")
	}
}
