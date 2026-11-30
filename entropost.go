// Package entropost is a client for the Entropost transactional email API:
// sending mail, reading the send log, and verifying webhook deliveries.
//
//	client := entropost.NewClient(os.Getenv("ENTROPOST_API_KEY"))
//	sent, err := client.Emails.Send(ctx, entropost.SendParams{
//		From:    entropost.ParseAddress("Example <receipts@example.com>"),
//		To:      []entropost.Address{{Email: "ada@example.org"}},
//		Subject: "Your receipt",
//		Text:    "Thanks for your order.",
//	})
package entropost

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// DefaultBaseURL is the API's address when WithBaseURL is not given.
const DefaultBaseURL = "https://api.entropost.com"

// errorBodyLimit bounds how much of an error answer is read.
const errorBodyLimit = 1 << 20

// Client calls the Entropost transactional API with one API key. It is safe
// for concurrent use.
type Client struct {
	// Emails sends mail and reads the send log.
	Emails *EmailsService

	apiKey     string
	baseURL    string
	httpClient *http.Client
}

// Option configures a Client.
type Option func(*Client)

// WithBaseURL sets the API's address, e.g. for a self-hosted server.
func WithBaseURL(baseURL string) Option {
	return func(c *Client) { c.baseURL = strings.TrimRight(baseURL, "/") }
}

// WithHTTPClient sets the HTTP client requests go through; the default is
// http.DefaultClient.
func WithHTTPClient(httpClient *http.Client) Option {
	return func(c *Client) { c.httpClient = httpClient }
}

// NewClient returns a client that authenticates with apiKey, a transactional
// API key ("eptx_…") from the dashboard.
func NewClient(apiKey string, opts ...Option) *Client {
	c := &Client{apiKey: apiKey, baseURL: DefaultBaseURL, httpClient: http.DefaultClient}
	for _, opt := range opts {
		opt(c)
	}
	c.Emails = &EmailsService{client: c}
	return c
}

// Error codes the API answers with. The server may add codes; Error.Code
// carries whatever it sent.
const (
	CodeInvalidRequest  = "invalid_request"
	CodeInvalidJSON     = "invalid_json"
	CodeUnauthenticated = "unauthenticated"
	CodeForbidden       = "forbidden"
	CodeNotFound        = "not_found"
	CodeConflict        = "conflict"
	CodePayloadTooLarge = "payload_too_large"
	CodeRateLimited     = "rate_limited"
	CodeInternalError   = "internal_error"
)

// Error is an error answer from the API. Use errors.As to reach it:
//
//	var apiErr *entropost.Error
//	if errors.As(err, &apiErr) && apiErr.Code == entropost.CodeRateLimited { … }
type Error struct {
	// StatusCode is the HTTP status.
	StatusCode int
	// Code is the API's error code, such as CodeRateLimited, or
	// "unknown_error" when the answer did not carry one.
	Code string
	// Message is the API's explanation.
	Message string
	// RetryAfter is how long the server asked to wait (Retry-After on a 429),
	// or zero when it did not say.
	RetryAfter time.Duration
}

// Error implements error.
func (e *Error) Error() string {
	return fmt.Sprintf("entropost: %d %s: %s", e.StatusCode, e.Code, e.Message)
}

// do sends one request and decodes a 2xx answer into out.
func (c *Client) do(ctx context.Context, method, path string, body any, header http.Header, out any) error {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("entropost: encode the request: %w", err)
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return fmt.Errorf("entropost: build the request: %w", err)
	}
	for name, values := range header {
		req.Header[name] = values
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("entropost: %s %s: %w", method, path, err)
	}
	// A response body's Close error says nothing the read did not.
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return errorFrom(resp)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("entropost: decode the answer to %s %s: %w", method, path, err)
	}
	return nil
}

// errorFrom reads an error answer: {"error":{"code","message"}}, or what is
// there when it is not that.
func errorFrom(resp *http.Response) error {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, errorBodyLimit))
	if err != nil {
		return fmt.Errorf("entropost: read the %d answer: %w", resp.StatusCode, err)
	}
	apiErr := &Error{
		StatusCode: resp.StatusCode,
		Code:       "unknown_error",
		Message:    strings.TrimSpace(string(raw)),
		RetryAfter: retryAfter(resp.Header.Get("Retry-After"), time.Now()),
	}
	if apiErr.Message == "" {
		apiErr.Message = http.StatusText(resp.StatusCode)
	}
	var envelope struct {
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &envelope) == nil && envelope.Error != nil {
		if envelope.Error.Code != "" {
			apiErr.Code = envelope.Error.Code
		}
		if envelope.Error.Message != "" {
			apiErr.Message = envelope.Error.Message
		}
	}
	return apiErr
}

// retryAfter reads Retry-After as delay-seconds or an HTTP date.
func retryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil && at.After(now) {
		return at.Sub(now).Round(time.Second)
	}
	return 0
}
