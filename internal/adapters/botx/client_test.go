package botx

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"

	"github.com/Seraf-seraf/yanineko/internal/app"
	"github.com/Seraf-seraf/yanineko/internal/domain"
)

func TestNewClientValidatesBotAPIOrigin(t *testing.T) {
	tests := []struct {
		name string
		url  string
		id   int64
		ok   bool
	}{
		{"https", "https://botx.example/api/bot/v1", 1, true},
		{"loopback", "http://127.0.0.1:8090/api/bot/v1", 1, true},
		{"other http", "http://example.test/api/bot/v1", 1, false},
		{"wrong path", "https://botx.example/api/v1", 1, false},
		{"query", "https://botx.example/api/bot/v1?key=x", 1, false},
		{"userinfo", "https://name:secret@botx.example/api/bot/v1", 1, false},
		{"missing key", "https://botx.example/api/bot/v1", 1, false},
		{"missing id", "https://botx.example/api/bot/v1", 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key := "test-key"
			if tt.name == "missing key" {
				key = ""
			}
			_, err := NewClient(tt.url, key, tt.id)
			if (err == nil) != tt.ok {
				t.Fatalf("NewClient() error = %v, want success %t", err, tt.ok)
			}
		})
	}
}

func TestPurchaseUsesOneDelegatedTransferAndNeverReadsWallet(t *testing.T) {
	var calls []string
	server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		assertBotRequest(t, r)
		switch {
		case r.URL.Path == "/api/bot/v1/transfers" && r.Method == http.MethodPost:
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				return
			}
			if body["userTelegramId"] != "300" || body["amountMinor"] != "24876" ||
				body["expectedRate"] != "0.5" || body["requestId"] != "order_yn_84" {
				t.Errorf("purchase body = %#v", body)
			}
			if _, ok := body["sourceBotId"]; ok {
				t.Error("purchase must debit user with userTelegramId")
			}
			writeJSON(w, map[string]any{
				"requestId": "order_yn_84", "kind": "transfer", "status": "confirmed",
				"operationId": "3", "quote": map[string]any{
					"amountMinor": "24876", "rate": "0.50", "feeMinor": "124", "totalMinor": "25000",
					"sender":    map[string]string{"kind": "user", "id": "2"},
					"recipient": map[string]string{"kind": "bot", "id": "1"},
					"initiator": "bot", "initiatorId": "1",
				},
			})
		default:
			http.NotFound(w, r)
		}
	})
	defer server.Close()
	client := newTestClient(t, server.URL)
	order := paidOrder()
	got := client.Purchase(context.Background(), order, app.Submit)
	if got.Status != app.PaymentConfirmed || got.OperationID != 3 {
		t.Fatalf("Purchase() = %+v", got)
	}
	if want := []string{"POST /api/bot/v1/transfers"}; !slices.Equal(calls, want) {
		t.Fatalf("requests = %v, want %v", calls, want)
	}
}

func TestVerifyBotChecksIdentityWithoutCheckingBalance(t *testing.T) {
	calls := 0
	server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		assertBotRequest(t, r)
		if r.URL.Path != "/api/bot/v1/wallet" || r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, map[string]string{
			"botId": "1", "username": "yanineko_cat_bot", "availableMinor": "0",
			"lockedMinor": "0", "revision": "1",
		})
	})
	defer server.Close()
	client := newTestClient(t, server.URL)
	if err := client.VerifyBot(context.Background(), "@yanineko_cat_bot"); err != nil {
		t.Fatal(err)
	}
	if err := client.VerifyBot(context.Background(), "another_bot"); err == nil {
		t.Fatal("VerifyBot accepted a different Telegram bot")
	}
	if calls != 2 {
		t.Fatalf("wallet calls = %d, want two identity lookups", calls)
	}
}

func TestPurchaseRejectsChangedQuoteAndMissingPermission(t *testing.T) {
	for _, tc := range []struct {
		name, code string
	}{
		{"rate changed", "quote_changed"},
		{"no permission", "permission_denied"},
		{"per-transfer limit", "permission_limit"},
		{"budget", "permission_budget"},
		{"player funds", "insufficient_funds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
				assertBotRequest(t, r)
				if tc.code == "quote_changed" {
					w.WriteHeader(http.StatusConflict)
				} else {
					w.WriteHeader(http.StatusUnprocessableEntity)
				}
				writeJSON(w, map[string]string{
					"requestId": "order_yn_84", "kind": "transfer", "status": "rejected",
					"code": tc.code, "createdAt": "2027-01-01T10:00:00Z",
				})
			})
			defer server.Close()
			got := newTestClient(t, server.URL).Purchase(context.Background(), paidOrder(), app.Submit)
			if got.Status != app.PaymentRejected || got.Code != tc.code {
				t.Fatalf("Purchase() = %+v", got)
			}
		})
	}
}

func TestReconcilePurchaseDoesNotChargeWhenLookupOnlyIsMissing(t *testing.T) {
	var calls []string
	server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		assertBotRequest(t, r)
		http.Error(w, "not found", http.StatusNotFound)
	})
	defer server.Close()
	client := newTestClient(t, server.URL)
	got := client.Purchase(context.Background(), paidOrder(), app.LookupOnly)
	if got.Status != app.PaymentUnknown {
		t.Fatalf("Purchase() = %+v", got)
	}
	if want := []string{"GET /api/bot/v1/requests/order_yn_84"}; !slices.Equal(calls, want) {
		t.Fatalf("requests = %v, want %v", calls, want)
	}
}

func TestRefundUsesOriginalReceiptAndConfirmsLinkedRefund(t *testing.T) {
	var calls []string
	server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		assertBotRequest(t, r)
		switch {
		case r.URL.Path == "/api/bot/v1/refunds" && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if len(body) != 2 || body["requestId"] != "yn_refund_3_1" || body["operationId"] != "3" {
				t.Errorf("refund body = %#v", body)
			}
			writeJSON(w, map[string]string{
				"requestId": "yn_refund_3_1", "kind": "refund", "status": "confirmed",
				"originalOperationId": "3", "operationId": "4", "amountMinor": "24876",
				"rate": "0.50", "feeMinor": "124", "totalMinor": "25000",
				"createdAt": "2027-01-01T10:00:00Z",
			})
		default:
			http.NotFound(w, r)
		}
	})
	defer server.Close()
	client := newTestClient(t, server.URL)
	order := paidOrder()
	order.Purchase.OperationID = 3
	order.Refund = domain.ImageOperation{RequestID: "yn_refund_3_1", Attempt: 1}
	got := client.Refund(context.Background(), order, app.Submit)
	if got.Status != app.PaymentConfirmed || got.OperationID != 4 {
		t.Fatalf("Refund() = %+v", got)
	}
	if want := []string{"POST /api/bot/v1/refunds"}; !slices.Equal(calls, want) {
		t.Fatalf("requests = %v, want %v", calls, want)
	}
}

func TestRefundAfterInsufficientFundsWaitsForBotFunds(t *testing.T) {
	var calls []string
	server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		assertBotRequest(t, r)
		if r.URL.Path != "/api/bot/v1/wallet" {
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		writeJSON(w, map[string]string{
			"botId": "1", "username": "yanineko_cat_bot", "availableMinor": "24875",
			"lockedMinor": "0", "revision": "1",
		})
	})
	defer server.Close()
	client := newTestClient(t, server.URL)
	order := paidOrder()
	order.Purchase.OperationID = 3
	order.Failure = "insufficient_funds"
	order.Refund = domain.ImageOperation{RequestID: "yn_refund_3_2", Attempt: 2}
	got := client.Refund(context.Background(), order, app.Submit)
	if got.Status != app.PaymentRejected || got.Code != "insufficient_funds" {
		t.Fatalf("Refund() = %+v", got)
	}
	if want := []string{"GET /api/bot/v1/wallet"}; !slices.Equal(calls, want) {
		t.Fatalf("requests = %v, want %v", calls, want)
	}
}

func TestRefundNeverChecksWalletBeforeFirstAttempt(t *testing.T) {
	var calls []string
	server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		assertBotRequest(t, r)
		w.WriteHeader(http.StatusUnprocessableEntity)
		writeJSON(w, map[string]string{
			"requestId": "yn_refund_3_1", "kind": "refund", "status": "rejected",
			"code": "insufficient_reserve", "originalOperationId": "3",
			"createdAt": "2027-01-01T10:00:00Z",
		})
	})
	defer server.Close()
	client := newTestClient(t, server.URL)
	order := paidOrder()
	order.Purchase.OperationID = 3
	order.Refund = domain.ImageOperation{RequestID: "yn_refund_3_1", Attempt: 1}
	got := client.Refund(context.Background(), order, app.Submit)
	if got.Status != app.PaymentRejected || got.Code != "insufficient_reserve" {
		t.Fatalf("Refund() = %+v", got)
	}
	if want := []string{"POST /api/bot/v1/refunds"}; !slices.Equal(calls, want) {
		t.Fatalf("requests = %v, want %v", calls, want)
	}
}

func TestAlreadyRefundedMustBeLinkedInHistory(t *testing.T) {
	var calls []string
	server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		assertBotRequest(t, r)
		switch r.URL.Path {
		case "/api/bot/v1/refunds":
			w.WriteHeader(http.StatusConflict)
			writeJSON(w, map[string]string{
				"requestId": "yn_refund_3_2", "kind": "refund", "status": "rejected",
				"code": "already_refunded", "originalOperationId": "3",
				"createdAt": "2027-01-01T10:00:00Z",
			})
		case "/api/bot/v1/operations/3":
			writeJSON(w, map[string]any{
				"operationId": "3", "kind": "transfer", "amountMinor": "24876",
				"feeMinor": "124", "refundOperationId": "4",
				"transfer": map[string]any{
					"sender":      map[string]string{"kind": "user", "id": "2"},
					"recipient":   map[string]string{"kind": "bot", "id": "1"},
					"amountMinor": "24876", "feeMinor": "124", "totalMinor": "25000",
					"rate": "0.50", "initiator": "bot", "initiatorId": "1",
				},
			})
		case "/api/bot/v1/operations/4":
			writeJSON(w, map[string]any{
				"operationId": "4", "kind": "refund", "amountMinor": "24876",
				"feeMinor": "124", "originalOperationId": "3",
				"transfer": map[string]any{
					"sender":      map[string]string{"kind": "bot", "id": "1"},
					"recipient":   map[string]string{"kind": "user", "id": "2"},
					"amountMinor": "24876", "feeMinor": "124", "totalMinor": "25000",
					"rate": "0.50", "initiator": "bot", "initiatorId": "1",
				},
			})
		default:
			http.NotFound(w, r)
		}
	})
	defer server.Close()
	client := newTestClient(t, server.URL)
	order := paidOrder()
	order.Purchase.OperationID = 3
	order.Refund = domain.ImageOperation{RequestID: "yn_refund_3_2", Attempt: 2}
	got := client.Refund(context.Background(), order, app.Submit)
	if got.Status != app.PaymentRefunded || got.OperationID != 4 {
		t.Fatalf("Refund() = %+v", got)
	}
	if want := []string{
		"POST /api/bot/v1/refunds",
		"GET /api/bot/v1/operations/3", "GET /api/bot/v1/operations/4",
	}; !slices.Equal(calls, want) {
		t.Fatalf("requests = %v, want %v", calls, want)
	}
}

func TestCheckPurchaseUsesLinkedTransferTermsNotSignedPostingDelta(t *testing.T) {
	for _, refunded := range []bool{false, true} {
		t.Run(strconv.FormatBool(refunded), func(t *testing.T) {
			server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
				assertBotRequest(t, r)
				switch r.URL.Path {
				case "/api/bot/v1/operations/3":
					original := map[string]any{
						"operationId": "3", "kind": "transfer", "amountMinor": "24876",
						"transfer": map[string]any{
							"sender":      map[string]string{"kind": "user", "id": "2"},
							"recipient":   map[string]string{"kind": "bot", "id": "1"},
							"amountMinor": "24876", "feeMinor": "124", "totalMinor": "25000",
							"rate": "0.50", "initiator": "bot", "initiatorId": "1",
						},
					}
					if refunded {
						original["refundOperationId"] = "4"
					}
					writeJSON(w, original)
				case "/api/bot/v1/operations/4":
					if !refunded {
						t.Error("unexpected refund lookup")
					}
					writeJSON(w, map[string]any{
						"operationId": "4", "kind": "refund", "amountMinor": "-24876",
						"feeMinor": "-124", "originalOperationId": "3",
						"transfer": map[string]any{
							"sender":      map[string]string{"kind": "bot", "id": "1"},
							"recipient":   map[string]string{"kind": "user", "id": "2"},
							"amountMinor": "24876", "feeMinor": "124", "totalMinor": "25000",
							"rate": "0.50", "initiator": "bot", "initiatorId": "1",
						},
					})
				default:
					http.NotFound(w, r)
				}
			})
			defer server.Close()
			order := paidOrder()
			order.Purchase.OperationID = 3
			got := newTestClient(t, server.URL).CheckPurchase(context.Background(), order)
			if refunded {
				if got.Status != app.PaymentRefunded || got.OperationID != 4 {
					t.Fatalf("CheckPurchase() = %+v", got)
				}
			} else if got.Status != app.PaymentConfirmed || got.OperationID != 3 {
				t.Fatalf("CheckPurchase() = %+v", got)
			}
		})
	}
}

func TestPurchaseLostResponseAndReconcile(t *testing.T) {
	var calls []string
	server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		assertBotRequest(t, r)
		switch r.URL.Path {
		case "/api/bot/v1/transfers":
			if len(calls) == 1 {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
			} else {
				writeJSON(w, confirmedPurchaseBody())
			}
		case "/api/bot/v1/requests/order_yn_84":
			writeJSON(w, map[string]any{
				"requestId": "order_yn_84", "kind": "transfer", "status": "confirmed",
				"operationId": "3", "quote": map[string]any{
					"amountMinor": "24876", "rate": "0.50", "feeMinor": "124", "totalMinor": "25000",
					"sender":    map[string]string{"kind": "user", "id": "2"},
					"recipient": map[string]string{"kind": "bot", "id": "1"},
					"initiator": "bot", "initiatorId": "1",
				},
			})
		default:
			http.NotFound(w, r)
		}
	})
	defer server.Close()
	client := newTestClient(t, server.URL)
	order := paidOrder()
	first := client.Purchase(context.Background(), order, app.Submit)
	if first.Status != app.PaymentUnknown || first.Code == "" {
		t.Fatalf("first Purchase() = %+v", first)
	}
	second := client.Purchase(context.Background(), order, app.Reconcile)
	if second.Status != app.PaymentConfirmed || second.OperationID != 3 {
		t.Fatalf("reconciled Purchase() = %+v", second)
	}
	if want := []string{
		"POST /api/bot/v1/transfers", "GET /api/bot/v1/requests/order_yn_84",
		"POST /api/bot/v1/transfers",
	}; !slices.Equal(calls, want) {
		t.Fatalf("requests = %v, want %v", calls, want)
	}
}

func TestAccessErrorIsDefinitiveOnlyOnFirstPurchaseSubmit(t *testing.T) {
	for _, mode := range []app.CommandMode{app.Submit, app.Reconcile} {
		t.Run(strconv.Itoa(int(mode)), func(t *testing.T) {
			server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
				assertBotRequest(t, r)
				if mode == app.Reconcile && r.Method == http.MethodGet {
					writeJSON(w, confirmedPurchaseBody())
					return
				}
				http.Error(w, `{"code":"forbidden"}`, http.StatusForbidden)
			})
			defer server.Close()
			got := newTestClient(t, server.URL).Purchase(context.Background(), paidOrder(), mode)
			want := app.PaymentRejected
			if mode == app.Reconcile {
				want = app.PaymentUnknown
			}
			if got.Status != want || got.Code != "forbidden" {
				t.Fatalf("Purchase() = %+v, want status %d", got, want)
			}
		})
	}
}

func TestRateUnavailableWithoutTransferPermission(t *testing.T) {
	server := testServer(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]string{"payment": "0.5"})
	})
	defer server.Close()
	if _, err := newTestClient(t, server.URL).Rate(t.Context()); err == nil {
		t.Fatal("transfer rate unavailable")
	}
}

func TestRateValueAndPurchaseReceiptCanUseDifferentDecimalScales(t *testing.T) {
	server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/bot/v1/rates":
			writeJSON(w, map[string]string{"transfer": "0.50"})
		case "/api/bot/v1/transfers":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				return
			}
			if body["expectedRate"] != "0.50" {
				t.Errorf("purchase expectedRate = %#v, want 0.50", body["expectedRate"])
			}
			purchase := confirmedPurchaseBody()
			purchase["quote"].(map[string]any)["rate"] = "0.5"
			writeJSON(w, purchase)
		default:
			http.NotFound(w, r)
		}
	})
	defer server.Close()
	client := newTestClient(t, server.URL)

	rate, err := client.Rate(context.Background())
	if err != nil || rate != "0.50" {
		t.Fatalf("Rate() = %q, %v; want 0.50", rate, err)
	}
	order := paidOrder()
	order.Quote, err = domain.QuoteForTotal(rate)
	if err != nil {
		t.Fatal(err)
	}
	got := client.Purchase(context.Background(), order, app.Submit)
	if got.Status != app.PaymentConfirmed || got.OperationID != 3 {
		t.Fatalf("Purchase() = %+v", got)
	}
}

func TestRefundNetworkFailureIsUnknownAndRetriesSameCommand(t *testing.T) {
	calls := 0
	server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch {
		case calls == 1 && r.Method == http.MethodPost:
			http.Error(w, "lost", http.StatusServiceUnavailable)
		case r.Method == http.MethodGet && r.URL.Path == "/api/bot/v1/requests/yn_refund_3_1":
			http.NotFound(w, r)
		case r.Method == http.MethodPost && r.URL.Path == "/api/bot/v1/refunds":
			writeJSON(w, confirmedRefundBody())
		default:
			t.Errorf("unexpected recovery request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	defer server.Close()
	order := paidOrder()
	order.Purchase.OperationID = 3
	order.Refund = domain.ImageOperation{RequestID: "yn_refund_3_1", Attempt: 1}
	client := newTestClient(t, server.URL)
	first := client.Refund(context.Background(), order, app.Submit)
	second := client.Refund(context.Background(), order, app.Reconcile)
	if first.Status != app.PaymentUnknown || second.Status != app.PaymentConfirmed || second.OperationID != 4 || calls != 3 {
		t.Fatalf("first=%+v second=%+v calls=%d", first, second, calls)
	}
}

func TestUnsafeOriginDoesNotLeakKeyThroughRedirect(t *testing.T) {
	targetCalls := 0
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { targetCalls++ }))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	client := newTestClient(t, redirect.URL)
	_, err := client.Rate(context.Background())
	if err == nil || targetCalls != 0 {
		t.Fatalf("Rate() err=%v target calls=%d", err, targetCalls)
	}
}

func testServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	return httptest.NewServer(handler)
}

func newTestClient(t *testing.T, origin string) *Client {
	t.Helper()
	client, err := NewClient(origin+"/api/bot/v1", "test-bot-key", 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func assertBotRequest(t *testing.T, r *http.Request) {
	t.Helper()
	if r.Header.Get("Authorization") != "Bearer test-bot-key" {
		t.Error("missing BOTX authorization")
	}
	if r.URL.Path != "/api/bot/v1/wallet" && r.Header.Get("Accept") != "application/json" {
		t.Error("missing JSON accept header")
	}
}

func paidOrder() domain.ImageOrder {
	return domain.ImageOrder{
		ID: "84", BotID: 1, AuthorID: 300, ProviderID: 1,
		Quote:    domain.ImageQuote{Rate: "0.5", Amount: 24876, Fee: 124},
		Purchase: domain.ImageOperation{RequestID: "order_yn_84", Attempt: 1},
	}
}

func confirmedPurchaseBody() map[string]any {
	return map[string]any{
		"requestId": "order_yn_84", "kind": "transfer", "status": "confirmed",
		"operationId": "3", "quote": map[string]any{
			"amountMinor": "24876", "rate": "0.50", "feeMinor": "124", "totalMinor": "25000",
			"sender":    map[string]string{"kind": "user", "id": "2"},
			"recipient": map[string]string{"kind": "bot", "id": "1"},
			"initiator": "bot", "initiatorId": "1",
		},
	}
}

func confirmedRefundBody() map[string]any {
	return map[string]any{
		"requestId": "yn_refund_3_1", "kind": "refund", "status": "confirmed",
		"originalOperationId": "3", "operationId": "4",
		"amountMinor": "24876", "rate": "0.50", "feeMinor": "124", "totalMinor": "25000",
	}
}

func writeJSON(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(body); err != nil {
		panic(err)
	}
}

func TestCanceledRequestDoesNotExposeSecret(t *testing.T) {
	calls := 0
	server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
	})
	defer server.Close()
	client := newTestClient(t, server.URL)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := client.Rate(ctx)
	if err == nil || calls != 0 {
		t.Fatalf("Rate() err=%v requests=%d", err, calls)
	}
}
