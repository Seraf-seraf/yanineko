package botx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Seraf-seraf/yanineko/internal/app"
	"github.com/Seraf-seraf/yanineko/internal/domain"
)

const (
	maxResponseBytes = 1 << 20
	maxCodeBytes     = 64
	apiPath          = "/api/bot/v1"
)

var publicCode = regexp.MustCompile("^[a-z][a-z0-9_]*$")

type Client struct {
	baseURL    string
	apiKey     string
	providerID int64
	http       *http.Client
}

type apiWalletRef struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type apiQuote struct {
	AmountMinor string       `json:"amountMinor"`
	FeeMinor    string       `json:"feeMinor"`
	TotalMinor  string       `json:"totalMinor"`
	Rate        string       `json:"rate"`
	Sender      apiWalletRef `json:"sender"`
	Recipient   apiWalletRef `json:"recipient"`
	Initiator   string       `json:"initiator"`
	InitiatorID string       `json:"initiatorId"`
}

type apiResult struct {
	RequestID           string      `json:"requestId"`
	Kind                string      `json:"kind"`
	Status              string      `json:"status"`
	Code                string      `json:"code"`
	OperationID         string      `json:"operationId"`
	OriginalOperationID string      `json:"originalOperationId"`
	RefundOperationID   string      `json:"refundOperationId"`
	AmountMinor         string      `json:"amountMinor"`
	FeeMinor            string      `json:"feeMinor"`
	TotalMinor          string      `json:"totalMinor"`
	Rate                string      `json:"rate"`
	Quote               *apiQuote   `json:"quote"`
	Payment             *apiInvoice `json:"payment"`
}

type apiOperation struct {
	OperationID         string    `json:"operationId"`
	OriginalOperationID string    `json:"originalOperationId"`
	RefundOperationID   string    `json:"refundOperationId"`
	Kind                string    `json:"kind"`
	Transfer            *apiQuote `json:"transfer"`
}

type apiWallet struct {
	BotID          int64  `json:"botId,string"`
	Username       string `json:"username"`
	AvailableMinor string `json:"availableMinor"`
	LockedMinor    string `json:"lockedMinor"`
}

type apiFailure struct {
	Code                string `json:"code"`
	Status              string `json:"status"`
	RequestID           string `json:"requestId"`
	Kind                string `json:"kind"`
	OriginalOperationID string `json:"originalOperationId"`
}

type responseError struct {
	code                string
	rejected            bool
	retryAfter          time.Duration
	requestID           string
	kind                string
	originalOperationID string
	authFailure         bool
}

func (e responseError) Error() string { return e.code }

// Open binds the client to the wallet identified by the API key.
func Open(ctx context.Context, baseURL, apiKey, telegramUsername string) (*Client, error) {
	client, err := newClient(baseURL, apiKey)
	if err != nil {
		return nil, err
	}
	wallet, err := client.wallet(ctx)
	if err != nil {
		client.Close()
		return nil, err
	}
	username := strings.TrimPrefix(strings.TrimSpace(telegramUsername), "@")
	if username == "" || !strings.EqualFold(wallet.Username, username) {
		client.Close()
		return nil, errors.New("BOTX wallet identity does not match Telegram bot")
	}
	client.providerID = wallet.BotID
	return client, nil
}

func newClient(baseURL, apiKey string) (*Client, error) {
	u, err := url.Parse(baseURL)
	if err != nil || u == nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		u.Opaque != "" || u.Path != apiPath || strings.TrimSpace(apiKey) != apiKey ||
		apiKey == "" || strings.ContainsAny(apiKey, "\r\n") {
		return nil, errors.New("invalid BOTX client configuration")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && isLoopback(u.Hostname())) {
		return nil, errors.New("BOTX requires HTTPS outside loopback")
	}
	if u.Hostname() == "" || u.Port() == "0" {
		return nil, errors.New("invalid BOTX API origin")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	httpClient := &http.Client{
		Transport: transport,
		Timeout:   app.BillingTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &Client{
		baseURL: strings.TrimRight(u.String(), "/"),
		apiKey:  apiKey,
		http:    httpClient,
	}, nil
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (c *Client) Close() error {
	if tr, ok := c.http.Transport.(*http.Transport); ok {
		tr.CloseIdleConnections()
	}
	return nil
}

func (c *Client) ProviderID() int64 {
	return c.providerID
}

func (c *Client) Rate(ctx context.Context) (string, error) {
	return c.rate(ctx, "transfer")
}

func (c *Client) InvoiceRate(ctx context.Context) (string, error) {
	return c.rate(ctx, "payment")
}

func (c *Client) rate(ctx context.Context, kind string) (string, error) {
	var rates map[string]string
	if err := c.get(ctx, "/rates", &rates); err != nil {
		return "", err
	}
	rate := rates[kind]
	if rate == "" {
		return "", errors.New("BOTX " + kind + " rate is unavailable")
	}
	return rate, nil
}

func (c *Client) Purchase(ctx context.Context, order domain.ImageOrder, mode app.CommandMode) app.PaymentResult {
	if mode != app.Submit && mode != app.Reconcile && mode != app.LookupOnly {
		return app.PaymentResult{Status: app.PaymentRejected, Code: "invalid_request"}
	}
	if !order.Invoice.ExpiresAt.IsZero() || !validPurchase(order, c.providerID) {
		return app.PaymentResult{Status: app.PaymentRejected, Code: "invalid_order"}
	}
	if mode != app.Submit {
		saved, err := c.lookup(ctx, order.Purchase.RequestID)
		switch {
		case errors.Is(err, errNotFound):
			if mode == app.LookupOnly {
				return app.PaymentResult{Status: app.PaymentUnknown, Code: "not_found"}
			}
		case err != nil:
			var failure responseError
			if errors.As(err, &failure) && failure.rejected &&
				failure.requestID == order.Purchase.RequestID && failure.kind == "transfer" &&
				failure.code != "idempotency_conflict" {
				return app.PaymentResult{Status: app.PaymentRejected, Code: failure.code}
			}
			return unknown(err)
		default:
			if result := c.purchaseResult(saved, order); result.Status != app.PaymentConfirmed {
				return result
			}
			// Replay the original command so BOTX checks Telegram ID and every term.
			savedID, ok := positiveInt64(saved.OperationID)
			if !ok {
				return app.PaymentResult{Status: app.PaymentUnknown, Code: "invalid_response"}
			}
			result := c.submitPurchase(ctx, order, false)
			if result.Status == app.PaymentConfirmed && result.OperationID != savedID {
				return app.PaymentResult{Status: app.PaymentUnknown, Code: "idempotency_conflict"}
			}
			return result
		}
	}
	return c.submitPurchase(ctx, order, mode == app.Submit)
}

func validPurchase(order domain.ImageOrder, providerID int64) bool {
	if providerID <= 0 || order.ProviderID != providerID || order.AuthorID <= 0 || order.ID == "" {
		return false
	}
	if !order.Invoice.ExpiresAt.IsZero() {
		return order.Purchase.RequestID == "yn_invoice_"+order.ID && order.Quote.Amount > 0 &&
			(order.Purchase.OperationID == 0 || order.Invoice.ID > 0 && order.Invoice.PayerID > 0)
	}
	quote, quoteErr := domain.QuoteForTotal(order.Quote.Rate)
	return quoteErr == nil && quote == order.Quote && order.Purchase.RequestID == "order_yn_"+order.ID
}

func (c *Client) submitPurchase(ctx context.Context, order domain.ImageOrder, initial bool) app.PaymentResult {
	body := struct {
		RequestID      string `json:"requestId"`
		UserTelegramID string `json:"userTelegramId"`
		Recipient      struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"recipient"`
		AmountMinor  string `json:"amountMinor"`
		ExpectedRate string `json:"expectedRate"`
		Message      string `json:"message"`
	}{
		RequestID:      order.Purchase.RequestID,
		UserTelegramID: strconv.FormatInt(order.AuthorID, 10),
		AmountMinor:    strconv.FormatInt(int64(order.Quote.Amount), 10),
		ExpectedRate:   order.Quote.Rate,
		Message:        "Генерация изображения " + order.Number(),
	}
	body.Recipient.Kind = "bot"
	body.Recipient.ID = strconv.FormatInt(c.providerID, 10)
	result, err := c.post(ctx, "/transfers", body)
	if err != nil {
		var failure responseError
		if initial && errors.As(err, &failure) && failure.authFailure {
			return app.PaymentResult{Status: app.PaymentRejected, Code: failure.code}
		}
		if errors.As(err, &failure) && failure.rejected &&
			failure.requestID == order.Purchase.RequestID && failure.kind == "transfer" &&
			failure.code != "idempotency_conflict" {
			return app.PaymentResult{Status: app.PaymentRejected, Code: failure.code, RetryAfter: failure.retryAfter}
		}
		return unknown(err)
	}
	return c.purchaseResult(result, order)
}

func (c *Client) purchaseResult(result apiResult, order domain.ImageOrder) app.PaymentResult {
	if result.RequestID != order.Purchase.RequestID || result.Kind != "transfer" ||
		result.Status != "confirmed" || result.Quote == nil {
		return app.PaymentResult{Status: app.PaymentUnknown, Code: "invalid_response"}
	}
	id, ok := positiveInt64(result.OperationID)
	if !ok || !purchaseQuoteMatches(*result.Quote, order, c.providerID) {
		return app.PaymentResult{Status: app.PaymentUnknown, Code: "invalid_response"}
	}
	return app.PaymentResult{Status: app.PaymentConfirmed, OperationID: id}
}

func purchaseQuoteMatches(q apiQuote, order domain.ImageOrder, providerID int64) bool {
	return q.AmountMinor == strconv.FormatInt(int64(order.Quote.Amount), 10) &&
		q.FeeMinor == strconv.FormatInt(int64(order.Quote.Fee), 10) &&
		q.TotalMinor == strconv.FormatInt(int64(domain.ImagePrice), 10) &&
		order.Quote.MatchesRate(q.Rate) && q.Sender.Kind == "user" && positiveID(q.Sender.ID) &&
		q.Recipient.Kind == "bot" && q.Recipient.ID == strconv.FormatInt(providerID, 10) &&
		q.Initiator == "bot" && q.InitiatorID == strconv.FormatInt(providerID, 10)
}

func (c *Client) lookup(ctx context.Context, requestID string) (apiResult, error) {
	var result apiResult
	err := c.get(ctx, "/requests/"+url.PathEscape(requestID), &result)
	if err != nil {
		return apiResult{}, err
	}
	if result.RequestID != requestID || (result.Kind != "transfer" && result.Kind != "refund") {
		return apiResult{}, responseError{code: "invalid_response"}
	}
	return result, nil
}

func (c *Client) Refund(ctx context.Context, order domain.ImageOrder, mode app.CommandMode) app.PaymentResult {
	if !validPurchase(order, c.providerID) || order.Purchase.OperationID <= 0 ||
		order.Refund.Attempt <= 0 ||
		order.Refund.RequestID != "yn_refund_"+strconv.FormatInt(order.Purchase.OperationID, 10)+"_"+strconv.Itoa(order.Refund.Attempt) ||
		(mode != app.Submit && mode != app.Reconcile && mode != app.LookupOnly) {
		return app.PaymentResult{Status: app.PaymentRejected, Code: "invalid_order"}
	}
	if mode == app.Submit && order.Failure == "insufficient_funds" {
		wallet, err := c.wallet(ctx)
		if err != nil {
			return unknown(err)
		}
		if wallet.BotID != c.providerID ||
			!greaterOrEqual(wallet.AvailableMinor, strconv.FormatInt(int64(order.Quote.Amount), 10)) {
			return app.PaymentResult{Status: app.PaymentRejected, Code: "insufficient_funds"}
		}
	}
	if mode != app.Submit {
		saved, err := c.lookup(ctx, order.Refund.RequestID)
		switch {
		case errors.Is(err, errNotFound):
			// A repeated POST with an identical key and body is safe.
		case err != nil:
			var failure responseError
			if errors.As(err, &failure) && failure.rejected &&
				failure.requestID == order.Refund.RequestID && failure.kind == "refund" &&
				failure.originalOperationID == strconv.FormatInt(order.Purchase.OperationID, 10) {
				if failure.code == "already_refunded" {
					return c.checkRefund(ctx, order)
				}
				if failure.code != "idempotency_conflict" {
					return app.PaymentResult{Status: app.PaymentRejected, Code: failure.code}
				}
			}
			return unknown(err)
		default:
			return c.refundResult(saved, order)
		}
	}
	if mode == app.LookupOnly {
		return app.PaymentResult{Status: app.PaymentUnknown, Code: "not_found"}
	}
	return c.submitRefund(ctx, order, mode == app.Submit)
}

func (c *Client) submitRefund(ctx context.Context, order domain.ImageOrder, initial bool) app.PaymentResult {
	body := struct {
		RequestID   string `json:"requestId"`
		OperationID string `json:"operationId"`
	}{
		RequestID:   order.Refund.RequestID,
		OperationID: strconv.FormatInt(order.Purchase.OperationID, 10),
	}
	result, err := c.post(ctx, "/refunds", body)
	if err != nil {
		var failure responseError
		if initial && errors.As(err, &failure) && failure.authFailure {
			return app.PaymentResult{Status: app.PaymentRejected, Code: failure.code}
		}
		if errors.As(err, &failure) && failure.rejected &&
			failure.requestID == order.Refund.RequestID && failure.kind == "refund" &&
			failure.originalOperationID == strconv.FormatInt(order.Purchase.OperationID, 10) {
			if failure.code == "already_refunded" {
				return c.checkRefund(ctx, order)
			}
			if failure.code != "idempotency_conflict" {
				return app.PaymentResult{Status: app.PaymentRejected, Code: failure.code, RetryAfter: failure.retryAfter}
			}
		}
		return unknown(err)
	}
	return c.refundResult(result, order)
}

func (c *Client) refundResult(result apiResult, order domain.ImageOrder) app.PaymentResult {
	if result.RequestID != order.Refund.RequestID || result.Kind != "refund" ||
		result.Status != "confirmed" ||
		result.OriginalOperationID != strconv.FormatInt(order.Purchase.OperationID, 10) {
		return app.PaymentResult{Status: app.PaymentUnknown, Code: "invalid_response"}
	}
	id, ok := positiveInt64(result.OperationID)
	if !ok || id == order.Purchase.OperationID ||
		!refundTotalsMatch(result.AmountMinor, result.FeeMinor, result.TotalMinor, result.Rate, order) {
		return app.PaymentResult{Status: app.PaymentUnknown, Code: "invalid_response"}
	}
	return app.PaymentResult{Status: app.PaymentConfirmed, OperationID: id}
}

func refundTotalsMatch(amount, fee, total, rate string, order domain.ImageOrder) bool {
	return amount == strconv.FormatInt(int64(order.Quote.Amount), 10) &&
		fee == strconv.FormatInt(int64(order.Quote.Fee), 10) &&
		total == strconv.FormatInt(int64(order.Quote.Amount+order.Quote.Fee), 10) && order.Quote.MatchesRate(rate)
}

func (c *Client) CheckPurchase(ctx context.Context, order domain.ImageOrder) app.PaymentResult {
	if !validPurchase(order, c.providerID) || order.Purchase.OperationID <= 0 {
		return app.PaymentResult{Status: app.PaymentRejected, Code: "invalid_order"}
	}
	if order.Invoice.ID > 0 {
		return c.readInvoice(ctx, order)
	}
	original, err := c.operation(ctx, order.Purchase.OperationID)
	if err != nil {
		return unknown(err)
	}
	if !originalMatches(original, order, c.providerID) {
		return app.PaymentResult{Status: app.PaymentUnknown, Code: "invalid_receipt"}
	}
	refundID, ok := optionalInt64(original.RefundOperationID)
	if !ok {
		return app.PaymentResult{Status: app.PaymentUnknown, Code: "invalid_receipt"}
	}
	if refundID == 0 {
		return app.PaymentResult{Status: app.PaymentConfirmed, OperationID: order.Purchase.OperationID}
	}
	refund, err := c.operation(ctx, refundID)
	if err != nil || !refundMatches(refund, order, c.providerID) ||
		refund.OriginalOperationID != strconv.FormatInt(order.Purchase.OperationID, 10) ||
		refund.Transfer.Recipient.ID != original.Transfer.Sender.ID {
		return app.PaymentResult{Status: app.PaymentUnknown, Code: "refund_history_unavailable"}
	}
	return app.PaymentResult{Status: app.PaymentRefunded, OperationID: refundID}
}

func (c *Client) checkRefund(ctx context.Context, order domain.ImageOrder) app.PaymentResult {
	result := c.CheckPurchase(ctx, order)
	if result.Status != app.PaymentRefunded {
		return app.PaymentResult{
			Status: app.PaymentUnknown, Code: "refund_not_confirmed", RetryAfter: result.RetryAfter,
		}
	}
	return result
}

func originalMatches(operation apiOperation, order domain.ImageOrder, providerID int64) bool {
	return operation.OperationID == strconv.FormatInt(order.Purchase.OperationID, 10) &&
		operation.Kind == "transfer" && operation.Transfer != nil &&
		purchaseQuoteMatches(*operation.Transfer, order, providerID)
}

func refundMatches(operation apiOperation, order domain.ImageOrder, providerID int64) bool {
	if operation.Kind != "refund" || operation.Transfer == nil {
		return false
	}
	q := operation.Transfer
	return operation.OperationID != strconv.FormatInt(order.Purchase.OperationID, 10) &&
		q.AmountMinor == strconv.FormatInt(int64(order.Quote.Amount), 10) &&
		q.FeeMinor == strconv.FormatInt(int64(order.Quote.Fee), 10) &&
		q.TotalMinor == strconv.FormatInt(int64(domain.ImagePrice), 10) &&
		order.Quote.MatchesRate(q.Rate) && q.Sender.Kind == "bot" &&
		q.Sender.ID == strconv.FormatInt(providerID, 10) &&
		q.Recipient.Kind == "user" && positiveID(q.Recipient.ID) &&
		q.Initiator == "bot" && q.InitiatorID == strconv.FormatInt(providerID, 10)
}

func (c *Client) operation(ctx context.Context, operationID int64) (apiOperation, error) {
	var result apiOperation
	path := "/operations/" + strconv.FormatInt(operationID, 10)
	if err := c.get(ctx, path, &result); err != nil {
		return apiOperation{}, err
	}
	if result.OperationID != strconv.FormatInt(operationID, 10) {
		return apiOperation{}, responseError{code: "invalid_response"}
	}
	return result, nil
}

var _ app.Billing = (*Client)(nil)

func (c *Client) wallet(ctx context.Context) (apiWallet, error) {
	var wallet apiWallet
	if err := c.get(ctx, "/wallet", &wallet); err != nil {
		return apiWallet{}, err
	}
	if wallet.BotID <= 0 || !nonnegativeInt64(wallet.AvailableMinor) ||
		!nonnegativeInt64(wallet.LockedMinor) {
		return apiWallet{}, responseError{code: "invalid_response"}
	}
	return wallet, nil
}

var errNotFound = errors.New("BOTX request not found")

func (c *Client) get(ctx context.Context, path string, result any) error {
	return c.request(ctx, http.MethodGet, path, nil, result)
}

func (c *Client) post(ctx context.Context, path string, body any) (apiResult, error) {
	var result apiResult
	err := c.request(ctx, http.MethodPost, path, body, &result)
	if err != nil {
		return apiResult{}, err
	}
	return result, nil
}

func (c *Client) request(ctx context.Context, method, path string, body, result any) error {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return responseError{code: "invalid_request"}
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return responseError{code: "invalid_request"}
	}
	request.Header.Set("Authorization", "Bearer "+c.apiKey)
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := c.http.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return responseError{code: "request_canceled"}
		}
		return responseError{code: "network_error"}
	}
	defer response.Body.Close()
	retryAfter := parseRetryAfter(response.Header.Get("Retry-After"), time.Now())
	data, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil || len(data) > maxResponseBytes {
		code := "invalid_response"
		if method == http.MethodPost {
			code = "response_unknown"
		}
		return responseError{code: code, retryAfter: retryAfter}
	}
	if response.StatusCode == http.StatusNotFound {
		return errNotFound
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		var failure apiFailure
		_ = json.Unmarshal(data, &failure)
		if failure.Status == "rejected" && failure.Code != "" && response.StatusCode < 500 {
			return responseError{
				code: safeCode(failure.Code, "invalid_response"), rejected: true, retryAfter: retryAfter,
				requestID: failure.RequestID, kind: failure.Kind,
				originalOperationID: failure.OriginalOperationID,
			}
		}
		if body != nil && (response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden) {
			return responseError{
				code: safeCode(failure.Code, "forbidden"), rejected: true,
				requestID: failure.RequestID, kind: failure.Kind,
				originalOperationID: failure.OriginalOperationID, retryAfter: retryAfter,
				authFailure: true,
			}
		}
		if method == http.MethodPost {
			return responseError{
				code: safeCode(failure.Code, "response_unknown"), retryAfter: retryAfter,
			}
		}
		return responseError{
			code: safeCode(failure.Code, "http_error"), retryAfter: retryAfter,
		}
	}
	if err := json.Unmarshal(data, result); err != nil {
		code := "invalid_response"
		if method == http.MethodPost {
			code = "response_unknown"
		}
		return responseError{code: code, retryAfter: retryAfter}
	}
	if envelope, ok := result.(*apiResult); ok {
		if envelope.Status == "rejected" {
			if envelope.Code == "" || envelope.RequestID == "" || envelope.Kind == "" {
				return responseError{code: "invalid_response", retryAfter: retryAfter}
			}
			return responseError{
				code: safeCode(envelope.Code, "invalid_response"), rejected: true, retryAfter: retryAfter,
				requestID: envelope.RequestID, kind: envelope.Kind,
				originalOperationID: envelope.OriginalOperationID,
			}
		}
		if envelope.Status != "confirmed" {
			return responseError{code: "response_unknown", retryAfter: retryAfter}
		}
	}
	return nil
}

func safeCode(code, fallback string) string {
	if code != "" && len(code) <= maxCodeBytes && publicCode.MatchString(code) {
		return code
	}
	return fallback
}

func parseRetryAfter(value string, now time.Time) time.Duration {
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil && seconds >= 0 {
		if seconds > math.MaxInt64/int64(time.Second) {
			return time.Duration(math.MaxInt64)
		}
		return time.Duration(seconds) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil && at.After(now) {
		return at.Sub(now)
	}
	return 0
}

func unknown(err error) app.PaymentResult {
	var failure responseError
	if errors.As(err, &failure) {
		return app.PaymentResult{
			Status: app.PaymentUnknown, Code: failure.code, RetryAfter: failure.retryAfter,
		}
	}
	return app.PaymentResult{Status: app.PaymentUnknown, Code: "request_unknown"}
}

func positiveID(value string) bool {
	v, ok := positiveInt64(value)
	return ok && strconv.FormatInt(v, 10) == value
}

func positiveInt64(value string) (int64, bool) {
	if value == "" || strings.HasPrefix(value, "+") {
		return 0, false
	}
	v, err := strconv.ParseInt(value, 10, 64)
	return v, err == nil && v > 0
}

func optionalInt64(value string) (int64, bool) {
	if value == "" || value == "0" {
		return 0, true
	}
	return positiveInt64(value)
}

func nonnegativeInt64(value string) bool {
	return value == "0" || positiveID(value)
}

func greaterOrEqual(value, minimum string) bool {
	left, okLeft := positiveInt64(value)
	right, okRight := positiveInt64(minimum)
	return okLeft && okRight && left >= right
}
