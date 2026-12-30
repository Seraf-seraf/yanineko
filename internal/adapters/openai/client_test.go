package openaiadapter

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openai/openai-go/v3/responses"
	"github.com/openai/openai-go/v3/shared"

	"github.com/Seraf-seraf/yanineko/internal/app"
	"github.com/Seraf-seraf/yanineko/internal/domain"
)

func TestRespondUsesResponsesAPIAndReturnsOpaqueState(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/responses/input_tokens"):
			var request map[string]any
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode token-count request: %v", err)
			}
			if request["model"] != "gpt-6-luna" || request["truncation"] != "disabled" {
				t.Errorf("token-count model/truncation = %v/%v", request["model"], request["truncation"])
			}
			writeTokenCount(w, 120)
		case strings.HasSuffix(r.URL.Path, "/responses"):
			var request struct {
				Model        string `json:"model"`
				Instructions string `json:"instructions"`
				Input        []struct {
					Role    string          `json:"role"`
					Content json.RawMessage `json:"content"`
				} `json:"input"`
				MaxOutputTokens int64  `json:"max_output_tokens"`
				Store           bool   `json:"store"`
				Truncation      string `json:"truncation"`
				Reasoning       struct {
					Effort string `json:"effort"`
				} `json:"reasoning"`
			}
			if got := r.Header.Get("Authorization"); got != "Bearer synthetic-openai-key" {
				t.Errorf("Authorization = %q, want configured bearer token", got)
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode response request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if request.Model != "gpt-6-luna" || request.Instructions != "Характер персонажа\nСтиль ответа\n\n"+authorInstructions {
				t.Errorf("model/instructions = %q/%q", request.Model, request.Instructions)
			}
			if len(request.Input) != 2 {
				t.Errorf("input items = %d, want 2", len(request.Input))
			} else {
				for index, expected := range []struct{ role, text string }{
					{role: "user", text: "Первое сообщение"},
					{role: "assistant", text: "Первый ответ"},
				} {
					var content string
					if err := json.Unmarshal(request.Input[index].Content, &content); err != nil {
						t.Errorf("input[%d].content is not text: %v", index, err)
					}
					if request.Input[index].Role != expected.role || content != expected.text {
						t.Errorf("input[%d] = %#v with content %q, want %s text %q", index, request.Input[index], content, expected.role, expected.text)
					}
				}
			}
			if request.MaxOutputTokens != MaxOutputTokens || request.Store || request.Truncation != "disabled" || request.Reasoning.Effort != "low" {
				t.Errorf("response controls = output:%d store:%t truncation:%q reasoning:%q", request.MaxOutputTokens, request.Store, request.Truncation, request.Reasoning.Effort)
			}
			writeResponse(w, `{"id":"resp_1","created_at":1,"model":"gpt-6-luna","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"  Продолжение беседы.  "}]}]}`)
		default:
			t.Errorf("unexpected request path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := newClient("synthetic-openai-key", "gpt-6-luna", server.URL, server.Client())
	got, err := client.Respond(context.Background(), domain.AgentRequest{
		Instructions: "Характер персонажа\nСтиль ответа",
		Messages: []domain.Message{
			{Role: domain.RoleUser, Text: "Первое сообщение"},
			{Role: domain.RoleAssistant, Text: "Первый ответ"},
		},
	}, nil)
	if err != nil {
		t.Fatalf("Respond() error = %v", err)
	}
	if got.Text != "Продолжение беседы." {
		t.Fatalf("Respond().Text = %q, want trimmed output", got.Text)
	}
	if !json.Valid(got.ItemsJSON) || got.ItemsJSON[0] != '[' {
		t.Fatalf("Respond().ItemsJSON = %s, want JSON array", got.ItemsJSON)
	}
}

func TestRespondSendsNamesWithoutTelegramIDs(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/responses/input_tokens") {
			writeTokenCount(w, 100)
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/responses") {
			http.NotFound(w, r)
			return
		}
		var request struct {
			Input []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"input"`
			Instructions string `json:"instructions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		if len(request.Input) != 2 {
			t.Errorf("input count = %d", len(request.Input))
			return
		}
		for i, want := range []struct{ participant, name, username string }{{"участник A", "Анна", "@first_name"}, {"участник B", "Анна", ""}} {
			var content struct {
				Participant string `json:"participant"`
				Name        string `json:"name"`
				Username    string `json:"username"`
				Text        string `json:"text"`
			}
			if err := json.Unmarshal([]byte(request.Input[i].Content), &content); err != nil {
				t.Error(err)
				continue
			}
			if content.Participant != want.participant || content.Name != want.name || content.Username != want.username {
				t.Errorf("author = %#v, want %#v", content, want)
			}
			if strings.Contains(request.Input[i].Content, "987654321987") {
				t.Error("Telegram ID was sent to model")
			}
		}
		if !strings.Contains(request.Instructions, "Текущий собеседник") {
			t.Error("current sender instruction missing")
		}
		writeResponse(w, `{"id":"resp_1","created_at":1,"model":"model","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Привет"}]}]}`)
	}))
	defer server.Close()
	client := newClient("synthetic-openai-key", "model", server.URL, server.Client())
	_, err := client.Respond(context.Background(), domain.AgentRequest{Instructions: "Персонаж", Messages: []domain.Message{
		{Role: domain.RoleUser, Text: "Привет", Author: &domain.Author{ID: 987654321987, Username: "first_name", Name: "Анна", Order: 1}},
		{Role: domain.RoleUser, Text: "Я тоже", Author: &domain.Author{ID: 987654321988, Name: "Анна", Order: 2}},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
}

func TestDescribeSendsImageAsDataURLAndReturnsText(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/responses") {
			t.Errorf("request path = %s, want /responses", r.URL.Path)
		}
		var request struct {
			Input []struct {
				Content []map[string]string `json:"content"`
			} `json:"input"`
			Store bool `json:"store"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode image description request: %v", err)
		}
		if request.Store || len(request.Input) != 1 || len(request.Input[0].Content) != 2 || request.Input[0].Content[1]["type"] != "input_image" {
			t.Errorf("description request structure = %#v, want stateless user image input", request)
		} else {
			imageURL := request.Input[0].Content[1]["image_url"]
			prefix := "data:image/png;base64,"
			if !strings.HasPrefix(imageURL, prefix) {
				t.Errorf("image_url = %q, want PNG data URL", imageURL)
			} else if decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(imageURL, prefix)); err != nil || string(decoded) != "private-frame-marker" {
				t.Errorf("decoded image data = %q, %v", decoded, err)
			}
		}
		writeResponse(w, `{"id":"resp_media","created_at":1,"model":"model","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"На картинке чёрная кошка."}]}]}`)
	}))
	defer server.Close()
	client := newClient("synthetic-openai-key", "model", server.URL, server.Client())
	description, err := client.Describe(context.Background(), 22, []domain.Image{{Data: []byte("private-frame-marker"), MIMEType: "image/png"}})
	if err != nil || description != "На картинке чёрная кошка." {
		t.Fatalf("Describe() = (%q, %v), want text description", description, err)
	}
}

func TestDescribeSendsAllAnimationFramesInOrder(t *testing.T) {
	const animationFrames = 4
	images := make([]domain.Image, animationFrames)
	for index := range images {
		images[index] = domain.Image{Data: []byte("frame-" + strconv.Itoa(index)), MIMEType: "image/png"}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Input []struct {
				Content []map[string]string `json:"content"`
			} `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode image description request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if len(request.Input) != 1 || len(request.Input[0].Content) != len(images)+1 {
			t.Errorf("description content count = %d, want text plus %d frames", len(request.Input[0].Content), len(images))
		} else {
			for index, image := range images {
				content := request.Input[0].Content[index+1]
				encoded := base64.StdEncoding.EncodeToString(image.Data)
				if content["type"] != "input_image" || content["image_url"] != "data:image/png;base64,"+encoded {
					t.Errorf("content[%d] = %#v, want frame %d in original order", index+1, content, index)
				}
			}
		}
		writeResponse(w, `{"id":"resp_media","created_at":1,"model":"model","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Видеоряд содержит несколько кадров."}]}]}`)
	}))
	defer server.Close()

	client := newClient("synthetic-openai-key", "model", server.URL, server.Client())
	description, err := client.Describe(context.Background(), 24, images)
	if err != nil || description != "Видеоряд содержит несколько кадров." {
		t.Fatalf("Describe() = (%q, %v), want text description", description, err)
	}
}

func TestDescribeRejectsIncompleteResponse(t *testing.T) {
	server := newBasicResponseServer(t, `{"id":"resp_media","created_at":1,"model":"model","status":"incomplete","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"частичное описание"}]}]}`, nil)
	defer server.Close()
	client := newClient("synthetic-openai-key", "model", server.URL, server.Client())
	if _, err := client.Describe(context.Background(), 23, []domain.Image{{Data: []byte("frame"), MIMEType: "image/png"}}); !errors.Is(err, ErrIncompleteResponse) {
		t.Fatalf("Describe() error = %v, want incomplete response", err)
	}
}

func TestRespondUsesConfiguredReasoningEffort(t *testing.T) {
	server := newBasicResponseServer(t, `{"id":"resp_1","created_at":1,"model":"model","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ответ"}]}]}`, func(r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/responses") {
			var request struct {
				Reasoning struct {
					Effort string `json:"effort"`
				} `json:"reasoning"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode request: %v", err)
			}
			if request.Reasoning.Effort != "medium" {
				t.Errorf("reasoning.effort = %q, want medium", request.Reasoning.Effort)
			}
		}
	})
	defer server.Close()

	client := newClient("synthetic-openai-key", "model", server.URL, server.Client())
	client.reasoningEffort = shared.ReasoningEffortMedium
	if _, err := client.Respond(context.Background(), requestWithUserMessage(), nil); err != nil {
		t.Fatalf("Respond() error = %v", err)
	}
}

func TestRespondRejectsInvalidInputBeforeRequest(t *testing.T) {
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	client := newClient("synthetic-openai-key", "model", server.URL, server.Client())

	tests := []struct {
		name    string
		request domain.AgentRequest
	}{
		{name: "empty instructions", request: domain.AgentRequest{Messages: []domain.Message{{Role: domain.RoleUser, Text: "hello"}}}},
		{name: "empty history", request: domain.AgentRequest{Instructions: "prompt"}},
		{name: "invalid role", request: domain.AgentRequest{Instructions: "prompt", Messages: []domain.Message{{Role: domain.Role("system"), Text: "not allowed"}}}},
		{name: "empty message", request: domain.AgentRequest{Instructions: "prompt", Messages: []domain.Message{{Role: domain.RoleUser, Text: "  "}}}},
		{name: "invalid model context", request: domain.AgentRequest{Instructions: "prompt", Context: domain.ModelContext{Initialized: true, ItemsJSON: []byte("not json")}, Messages: []domain.Message{{Role: domain.RoleUser, Text: "hello"}}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := client.Respond(context.Background(), test.request, nil)
			if !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("Respond() error = %v, want ErrInvalidRequest", err)
			}
		})
	}
	if requests.Load() != 0 {
		t.Fatalf("HTTP requests = %d, want 0", requests.Load())
	}
}

func TestRespondRejectsEmptyAndIncompleteOutput(t *testing.T) {
	for _, test := range []struct {
		name      string
		response  string
		wantError error
	}{
		{name: "empty", response: `{"id":"resp_1","created_at":1,"model":"model","status":"completed","output":[]}`, wantError: ErrEmptyResponse},
		{name: "incomplete", response: `{"id":"resp_1","created_at":1,"model":"model","status":"incomplete","output":[]}`, wantError: ErrIncompleteResponse},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := newBasicResponseServer(t, test.response, nil)
			defer server.Close()
			client := newClient("synthetic-openai-key", "model", server.URL, server.Client())
			_, err := client.Respond(context.Background(), requestWithUserMessage(), nil)
			if !errors.Is(err, test.wantError) {
				t.Fatalf("Respond() error = %v, want %v", err, test.wantError)
			}
		})
	}
}

func TestRespondStoresTheSameTextThatFitsTelegram(t *testing.T) {
	text := strings.Repeat("я", domain.MaxOutgoingTextRunes+17)
	response := `{"id":"resp_1","created_at":1,"model":"model","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` + text + `"}]}]}`
	server := newBasicResponseServer(t, response, nil)
	defer server.Close()
	client := newClient("synthetic-openai-key", "model", server.URL, server.Client())

	result, err := client.Respond(context.Background(), requestWithUserMessage(), nil)
	if err != nil {
		t.Fatalf("Respond() error = %v", err)
	}
	if len([]rune(result.Text)) != domain.MaxOutgoingTextRunes || result.Text != strings.Repeat("я", domain.MaxOutgoingTextRunes) {
		t.Fatalf("returned text has %d runes, want exactly %d", len([]rune(result.Text)), domain.MaxOutgoingTextRunes)
	}
	if strings.Contains(string(result.ItemsJSON), text) || !strings.Contains(string(result.ItemsJSON), result.Text) {
		t.Fatalf("opaque state does not match the text delivered to Telegram")
	}
}

func TestFunctionCallsPreserveRegisteredNameAndID(t *testing.T) {
	var response responses.Response
	if err := json.Unmarshal([]byte(`{"output":[{"type":"function_call","call_id":"lookup-1","name":"lookup_time","arguments":"{}"}]}`), &response); err != nil {
		t.Fatal(err)
	}
	calls, err := functionCalls(response.Output)
	if err != nil || len(calls) != 1 || calls[0].Name != "lookup_time" || calls[0].CallID != "lookup-1" {
		t.Fatalf("calls = %+v, err = %v", calls, err)
	}
}

func TestRespondRunsLocalWorldMemoryTool(t *testing.T) {
	var logOutput bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logOutput, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	var responseCalls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/responses/input_tokens"):
			var request map[string]any
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode token-count request: %v", err)
			}
			if request["tool_choice"] != "auto" || request["parallel_tool_calls"] != false {
				t.Errorf("tool count controls = %v/%v", request["tool_choice"], request["parallel_tool_calls"])
			}
			writeTokenCount(w, 100)
		case strings.HasSuffix(r.URL.Path, "/responses"):
			var request map[string]any
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode response request: %v", err)
			}
			if request["tool_choice"] != "auto" || request["parallel_tool_calls"] != false || request["store"] != false {
				t.Errorf("response controls = tool:%v parallel:%v store:%v", request["tool_choice"], request["parallel_tool_calls"], request["store"])
			}
			tools, ok := request["tools"].([]any)
			if !ok || len(tools) != 1 {
				t.Errorf("tools = %v, want one local memory tool", request["tools"])
			} else {
				tool, _ := tools[0].(map[string]any)
				if tool["name"] != app.MemoryToolName || tool["strict"] != true {
					t.Errorf("tool config = %v", tool)
				}
			}
			if responseCalls.Add(1) == 1 {
				writeResponse(w, `{"id":"resp_tool","created_at":1,"model":"model","status":"completed","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"search_world_memory","arguments":"{\"query\":\"QUERY_ONLY_MARKER\"}","status":"completed"}],"usage":{"input_tokens":17,"input_tokens_details":{},"output_tokens":3,"output_tokens_details":{},"total_tokens":20}}`)
				return
			}
			writeResponse(w, `{"id":"resp_final","created_at":2,"model":"model","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"RESPONSE_ONLY_MARKER"}]}],"usage":{"input_tokens":23,"input_tokens_details":{},"output_tokens":6,"output_tokens_details":{},"total_tokens":29}}`)
		default:
			t.Errorf("unexpected request path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	memory := &fakeMemory{result: `{"query":"RESULT_QUERY_MARKER","facts":[{"id":"anime.aya","subject":"Ая","kind":"text","summary":"FACT_CONTENT_MARKER"}]}`}
	client := newClient("synthetic-openai-key", "model", server.URL, server.Client())
	request := domain.AgentRequest{
		UpdateID:     654,
		Instructions: "PROMPT_ONLY_MARKER",
		Messages:     []domain.Message{{Role: domain.RoleUser, Text: "MESSAGE_ONLY_MARKER"}},
	}
	result, err := client.Respond(context.Background(), request, app.NewTurn(request.UpdateID, []app.Tool{app.MemoryTool(memory.Search)}))
	if err != nil {
		t.Fatalf("Respond() error = %v", err)
	}
	if result.Text != "RESPONSE_ONLY_MARKER" || memory.query != "QUERY_ONLY_MARKER" {
		t.Fatalf("result/query = %q/%q", result.Text, memory.query)
	}
	if responseCalls.Load() != 2 {
		t.Fatalf("response calls = %d, want 2", responseCalls.Load())
	}
	if !strings.Contains(string(result.ItemsJSON), "function_call_output") || !strings.Contains(string(result.ItemsJSON), "search_world_memory") {
		t.Fatalf("opaque state lost tool exchange: %s", result.ItemsJSON)
	}
	logs := logOutput.String()
	for _, expected := range []string{"\"phase\":\"memory_search\"", "\"event\":\"stage_completed\"", "\"fact_ids\":[\"anime.aya\"]", "\"update_id\":654", "\"input_tokens\":23", "\"output_tokens\":6"} {
		if !strings.Contains(logs, expected) {
			t.Errorf("logs do not include %q: %s", expected, logs)
		}
	}
	for _, forbidden := range []string{"QUERY_ONLY_MARKER", "RESULT_QUERY_MARKER", "PROMPT_ONLY_MARKER", "MESSAGE_ONLY_MARKER", "RESPONSE_ONLY_MARKER", "FACT_CONTENT_MARKER", "synthetic-openai-key"} {
		if strings.Contains(logs, forbidden) {
			t.Errorf("logs contain sensitive marker %q: %s", forbidden, logs)
		}
	}
}

func TestRespondWithoutMemoryToolDoesNotLogSearch(t *testing.T) {
	var logOutput bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logOutput, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	server := newBasicResponseServer(t, `{"id":"resp_1","created_at":1,"model":"model","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer"}]}]}`, nil)
	defer server.Close()
	client := newClient("synthetic-openai-key", "model", server.URL, server.Client())
	request := requestWithUserMessage()
	request.UpdateID = 655
	if _, err := client.Respond(context.Background(), request, nil); err != nil {
		t.Fatalf("Respond() error = %v", err)
	}
	if strings.Contains(logOutput.String(), `"phase":"memory_search"`) {
		t.Fatalf("logs contain a memory search phase without a call: %s", logOutput.String())
	}
}

func TestRespondCompactsBeforeCrossingContextPriceThreshold(t *testing.T) {
	var countCalls atomic.Int64
	var compactCalls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/responses/input_tokens"):
			call := countCalls.Add(1)
			if call == 1 {
				writeTokenCount(w, MaxContextTokens)
			} else {
				writeTokenCount(w, 100)
			}
		case strings.HasSuffix(r.URL.Path, "/responses/compact"):
			compactCalls.Add(1)
			writeResponse(w, `{"id":"compact_1","created_at":1,"object":"response.compaction","output":[{"type":"message","role":"user","content":[{"type":"input_text","text":"{\"participant\":\"A\",\"name\":\"Анна\",\"username\":\"@alice\",\"text\":\"hello\"}"}]},{"type":"compaction","encrypted_content":"opaque compacted state"}],"usage":{"input_tokens":200000,"output_tokens":100,"total_tokens":200100}}`)
		case strings.HasSuffix(r.URL.Path, "/responses"):
			var request struct {
				Input []map[string]any `json:"input"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode response request: %v", err)
			}
			compactionPreserved := false
			for _, item := range request.Input {
				if item["type"] == "compaction" && item["encrypted_content"] == "opaque compacted state" {
					compactionPreserved = true
				}
			}
			if !compactionPreserved {
				t.Errorf("next response input lost canonical compaction output: %#v", request.Input)
			}
			if len(request.Input) != 2 || request.Input[0]["type"] != "message" || request.Input[0]["role"] != "user" {
				t.Errorf("next response input pruned retained message from compaction: %#v", request.Input)
			}
			encoded, err := json.Marshal(request.Input)
			if err != nil || !strings.Contains(string(encoded), "@alice") || !strings.Contains(string(encoded), "Анна") {
				t.Errorf("compaction lost retained author metadata: %s, %v", encoded, err)
			}
			writeResponse(w, `{"id":"resp_1","created_at":2,"model":"model","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ответ"}]}]}`)
		default:
			t.Errorf("unexpected request path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := newClient("synthetic-openai-key", "model", server.URL, server.Client())
	request := requestWithUserMessage()
	request.Messages[0].Author = &domain.Author{ID: 9876543210, Username: "alice", Name: "Анна", Order: 1}
	if _, err := client.Respond(context.Background(), request, nil); err != nil {
		t.Fatalf("Respond() error = %v", err)
	}
	if countCalls.Load() != 3 || compactCalls.Load() != 1 {
		t.Fatalf("token-count/compact calls = %d/%d, want 3/1", countCalls.Load(), compactCalls.Load())
	}
}

func TestRespondRefusesCompactionAtHighPriceThreshold(t *testing.T) {
	var countCalls atomic.Int64
	var compactCalls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/responses/input_tokens") {
			if countCalls.Add(1) == 1 {
				writeTokenCount(w, MaxContextTokens)
			} else {
				writeTokenCount(w, HighPriceThresholdTokens)
			}
			return
		}
		if strings.HasSuffix(r.URL.Path, "/responses/compact") {
			compactCalls.Add(1)
		}
		t.Errorf("unexpected request %s", r.URL.Path)
		http.NotFound(w, r)
	}))
	defer server.Close()

	client := newClient("synthetic-openai-key", "model", server.URL, server.Client())
	_, err := client.Respond(context.Background(), requestWithUserMessage(), nil)
	if !errors.Is(err, ErrContextTooLarge) {
		t.Fatalf("Respond() error = %v, want ErrContextTooLarge", err)
	}
	if countCalls.Load() != 2 || compactCalls.Load() != 0 {
		t.Fatalf("token-count/compact calls = %d/%d, want 2/0", countCalls.Load(), compactCalls.Load())
	}
}

func TestRespondPropagatesCancellationWithoutReturningText(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/responses/input_tokens") {
			t.Errorf("request path = %s, want token count", r.URL.Path)
		}
		close(started)
		select {
		case <-r.Context().Done():
		case <-release:
			writeTokenCount(w, 100)
		}
	}))
	defer server.Close()
	defer close(release)
	client := newClient("synthetic-openai-key", "model", server.URL, server.Client())
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		response, err := client.Respond(ctx, requestWithUserMessage(), nil)
		if response.Text != "" && err != nil {
			result <- errors.New("Respond() returned text together with an error")
			return
		}
		result <- err
	}()
	select {
	case <-started:
		cancel()
	case <-time.After(time.Second):
		cancel()
		t.Fatal("request did not reach local mock server")
	}
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Respond() error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Respond() did not return after cancellation")
	}
}

func TestRespondDoesNotExposeAPIErrorBodyOrCredential(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"private diagnostic"}}`))
	}))
	defer server.Close()
	client := newClient("synthetic-openai-key", "model", server.URL, server.Client())
	_, err := client.Respond(context.Background(), requestWithUserMessage(), nil)
	if !errors.Is(err, ErrRequestFailed) {
		t.Fatalf("Respond() error = %v, want ErrRequestFailed", err)
	}
	if strings.Contains(err.Error(), "private diagnostic") || strings.Contains(err.Error(), "synthetic-openai-key") {
		t.Fatalf("error leaked response data or credential: %v", err)
	}
}

type fakeMemory struct {
	query  string
	result string
}

func (m *fakeMemory) Search(_ context.Context, query string) (domain.ToolOutput, error) {
	m.query = query
	return domain.ToolOutput{Text: m.result}, nil
}

func requestWithUserMessage() domain.AgentRequest {
	return domain.AgentRequest{Instructions: "prompt", Messages: []domain.Message{{Role: domain.RoleUser, Text: "hello"}}}
}

func newBasicResponseServer(t *testing.T, response string, inspect func(*http.Request)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if inspect != nil {
			inspect(r)
		}
		if strings.HasSuffix(r.URL.Path, "/responses/input_tokens") {
			writeTokenCount(w, 100)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/responses") {
			writeResponse(w, response)
			return
		}
		t.Errorf("unexpected request path %s", r.URL.Path)
		http.NotFound(w, r)
	}))
}

func writeTokenCount(w http.ResponseWriter, tokens int64) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"object":"response.input_tokens","input_tokens":` + strconv.FormatInt(tokens, 10) + `}`))
}

func writeResponse(w http.ResponseWriter, response string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(response))
}

func TestRespondKeepsToolImagesOnlyForCurrentTurn(t *testing.T) {
	var responsesSeen atomic.Int64
	var counts atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/responses/input_tokens"):
			if counts.Add(1) == 2 {
				writeTokenCount(w, 240000)
				return
			}
			writeTokenCount(w, 100)
		case strings.HasSuffix(r.URL.Path, "/responses/compact"):
			if bytes.Contains(body, []byte("data:image")) {
				t.Error("compacted temporary file")
			}
			writeResponse(w, `{"id":"summary","object":"response.compaction","output":[{"type":"compaction","encrypted_content":"opaque"}]}`)
		case strings.HasSuffix(r.URL.Path, "/responses"):
			if responsesSeen.Add(1) == 1 {
				writeResponse(w, `{"status":"completed","output":[{"type":"function_call","name":"read_material","call_id":"ref-1","arguments":"{}"}]}`)
				return
			}
			for _, marker := range []string{"ref-1", "data:image/png;base64,", "portrait", "opaque"} {
				if !bytes.Contains(body, []byte(marker)) {
					t.Errorf("missing %s in follow-up", marker)
				}
			}
			writeResponse(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Рыжие волосы."}]}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	tools := app.NewTurn(42, []app.Tool{{Spec: domain.ToolSpec{Name: "read_material", Parameters: map[string]any{"type": "object"}}, MaxCalls: 1,
		Read: func(context.Context, int64, domain.ToolCall) (domain.ToolOutput, error) {
			return domain.ToolOutput{Text: "portrait", Images: []domain.ToolImage{{Key: "face", Label: "portrait", Image: domain.Image{Data: []byte("image-data"), MIMEType: "image/png"}}}}, nil
		}}})
	client := newClient("test", "test", server.URL, server.Client())
	result, err := client.Respond(t.Context(), requestWithUserMessage(), tools)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(result.ItemsJSON, []byte("data:image")) || !bytes.Contains(result.ItemsJSON, []byte("portrait")) {
		t.Fatalf("archived unexpected media %s", result.ItemsJSON)
	}
	if _, err := decodeContext(domain.ModelContext{Initialized: true, ItemsJSON: result.ItemsJSON}); err != nil {
		t.Fatal(err)
	}
}
