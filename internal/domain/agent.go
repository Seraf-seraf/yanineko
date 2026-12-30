package domain

import (
	"context"
	"encoding/json"
)

// ModelContext holds the opaque Responses API input item stream from the last
// successfully generated model turn. The transcript remains stored separately.
type ModelContext struct {
	ThroughMessageOrder int64
	ItemsJSON           json.RawMessage
	Initialized         bool
}

type AgentRequest struct {
	UpdateID     int64
	Instructions string
	RequiredTool string
	Context      ModelContext
	Messages     []Message
}

type AgentResult struct {
	Refused   bool
	Proposal  *ToolCall
	Text      string
	ItemsJSON json.RawMessage
}

// ToolSpec describes a capability of this turn without provider-specific types.
type ToolSpec struct {
	Name        string
	Description string
	Parameters  map[string]any
	Proposal    bool
}

type ToolCall struct {
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type ToolImage struct {
	Key   string
	Label string
	Image Image
}

type ToolOutput struct {
	Text    string
	Images  []ToolImage
	FactIDs []string
}

// AgentTools only gives the model adapter access to read operations.
type AgentTools interface {
	Specs() []ToolSpec
	Read(context.Context, ToolCall) (ToolOutput, error)
}
