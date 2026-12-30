package app

import (
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/Seraf-seraf/yanineko/internal/domain"
	"github.com/Seraf-seraf/yanineko/internal/observability"
)

const (
	MemoryToolName          = "search_world_memory"
	maxMemorySearchCalls    = 3
	maxMemoryQueryRunes     = 1000
	maxMemoryQueryBytes     = 4096
	maxMemoryArgumentsBytes = 8 * 1024
	maxMemoryResultBytes    = 12 * 1024
)

func MemoryTool(lookup func(context.Context, string) (domain.ToolOutput, error)) Tool {
	return Tool{
		Spec: domain.ToolSpec{
			Name:        MemoryToolName,
			Description: "Ищет сведения в базе знаний текущей роли. Уточняй факты по названию, имени или описанию. Для внешности и движения используй подходящие материалы из результатов.",
			Parameters: map[string]any{
				"type": "object", "additionalProperties": false,
				"properties": map[string]any{"query": map[string]any{"type": "string", "minLength": 1, "maxLength": maxMemoryQueryRunes}},
				"required":   []string{"query"},
			},
		},
		MaxCalls: maxMemorySearchCalls,
		Read: func(ctx context.Context, updateID int64, call domain.ToolCall) (domain.ToolOutput, error) {
			stage := observability.Start(ctx, updateID, "memory_search")
			var args struct {
				Query string `json:"query"`
			}
			if len(call.Arguments) > maxMemoryArgumentsBytes || decodeArguments(call.Arguments, &args) != nil {
				return domain.ToolOutput{}, ErrInvalidToolCall
			}
			query := strings.TrimSpace(args.Query)
			if query == "" || len(query) > maxMemoryQueryBytes || utf8.RuneCountInString(query) > maxMemoryQueryRunes {
				return domain.ToolOutput{}, ErrInvalidToolCall
			}
			output, err := lookup(ctx, query)
			if err != nil {
				stage.Fail(ctx, "memory_search_failed")
				return domain.ToolOutput{}, err
			}
			var result struct {
				Facts []struct {
					ID string `json:"id"`
				} `json:"facts"`
			}
			if len(output.Text) > maxMemoryResultBytes || json.Unmarshal([]byte(output.Text), &result) != nil {
				return domain.ToolOutput{}, ErrInvalidToolCall
			}
			for _, fact := range result.Facts {
				output.FactIDs = append(output.FactIDs, fact.ID)
			}
			stage.Complete(ctx, "result_count", len(result.Facts), "fact_ids", output.FactIDs)
			return output, nil
		},
	}
}
