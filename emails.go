package entropost

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"iter"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Address is a mailbox: an address with an optional display name.
type Address struct {
	Email string `json:"email"`
	Name  string `json:"name,omitempty"`
}

var namedAddress = regexp.MustCompile(`^(.*?)\s*<([^<>]+)>$`)

// ParseAddress reads "a@example.org", "Ada <a@example.org>" or
// `"Lovelace, Ada" <a@example.org>` into an Address. It does not validate the
// address; the server does that when the mail is sent.
func ParseAddress(s string) Address {
	s = strings.TrimSpace(s)
	match := namedAddress.FindStringSubmatch(s)
	if match == nil {
		return Address{Email: s}
	}
	name := strings.TrimSpace(match[1])
	if len(name) >= 2 && strings.HasPrefix(name, `"`) && strings.HasSuffix(name, `"`) {
		name = name[1 : len(name)-1]
	}
	return Address{Email: strings.TrimSpace(match[2]), Name: name}
}

// Attachment is a file attached to a send.
type Attachment struct {
	Filename string
	// Content is the file's bytes; they are base64-encoded on the wire.
	Content []byte
	// ContentType is the file's media type; the server uses
	// application/octet-stream when it is empty.
	ContentType string
}

// Tag is a program's own label on a send. Name and Value are 1 to 256
// letters, digits, "_" or "-". Tags filter the send log (ListParams.Tag) and
// ride every webhook delivery about the send.
type Tag struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// SendParams is a message to send. From is required, at least one of To, CC
// or BCC, and Text or HTML.
type SendParams struct {
	From        Address
	To          []Address
	CC          []Address
	BCC         []Address
	ReplyTo     *Address
	Subject     string
	Text        string
	HTML        string
	Attachments []Attachment
	// Tags are up to 10 labels, each Name at most once.
	Tags []Tag
	// ScheduledAt sends the message later: in the future, at most 30 days
	// ahead. The message is checked and the key's budget spent now; the
	// answer's status is StatusScheduled. Cancel it with EmailsService.Cancel
	// before then.
	ScheduledAt *time.Time
}

// wireSend is the request body; unset optionals are left out because the
// server refuses unknown fields and treats present ones as given.
type wireSend struct {
	From        Address          `json:"from"`
	To          []Address        `json:"to,omitempty"`
	CC          []Address        `json:"cc,omitempty"`
	BCC         []Address        `json:"bcc,omitempty"`
	ReplyTo     *Address         `json:"reply_to,omitempty"`
	Subject     string           `json:"subject"`
	Text        string           `json:"text,omitempty"`
	HTML        string           `json:"html,omitempty"`
	Attachments []wireAttachment `json:"attachments,omitempty"`
	Tags        []Tag            `json:"tags,omitempty"`
	ScheduledAt *time.Time       `json:"scheduled_at,omitempty"`
}

// toWire encodes params as the request body, attachments in base64.
func toWire(params SendParams) wireSend {
	body := wireSend{
		From:        params.From,
		To:          params.To,
		CC:          params.CC,
		BCC:         params.BCC,
		ReplyTo:     params.ReplyTo,
		Subject:     params.Subject,
		Text:        params.Text,
		HTML:        params.HTML,
		Tags:        params.Tags,
		ScheduledAt: params.ScheduledAt,
	}
	for _, attachment := range params.Attachments {
		body.Attachments = append(body.Attachments, wireAttachment{
			Filename:      attachment.Filename,
			ContentType:   attachment.ContentType,
			ContentBase64: base64.StdEncoding.EncodeToString(attachment.Content),
		})
	}
	return body
}

type wireAttachment struct {
	Filename      string `json:"filename"`
	ContentType   string `json:"content_type,omitempty"`
	ContentBase64 string `json:"content_base64"`
}

// SendOption configures one Send or Batch call.
type SendOption func(*sendOptions)

type sendOptions struct {
	idempotencyKey string
}

// idempotencyHeader is the Idempotency-Key header opts ask for, if any.
func idempotencyHeader(opts []SendOption) http.Header {
	var options sendOptions
	for _, opt := range opts {
		opt(&options)
	}
	header := http.Header{}
	if options.idempotencyKey != "" {
		header.Set("Idempotency-Key", options.idempotencyKey)
	}
	return header
}

// WithIdempotencyKey makes a retried send safe: a second send with the same
// key (and API key) returns the first attempt instead of sending again. At
// most 200 characters for Send. For Batch it is at most 196 characters, and
// email i of the batch is retried safely as "key:i".
func WithIdempotencyKey(key string) SendOption {
	return func(o *sendOptions) { o.idempotencyKey = key }
}

// SendStatus is a send's own state at the mail server.
type SendStatus string

// Send statuses.
const (
	// StatusScheduled is a send waiting for its ScheduledAt.
	StatusScheduled SendStatus = "scheduled"
	// StatusCanceled is a scheduled send canceled before it went.
	StatusCanceled   SendStatus = "canceled"
	StatusProcessing SendStatus = "processing"
	StatusSent       SendStatus = "sent"
	StatusFailed     SendStatus = "failed"
	StatusUncertain  SendStatus = "uncertain"
)

// EventType is the type of a send's event, and of the webhook delivery about
// it.
type EventType string

// Event types.
const (
	// EventScheduled: the send was scheduled for later; Detail is when.
	EventScheduled EventType = "email.scheduled"
	// EventCanceled: the scheduled send was canceled before it went.
	EventCanceled        EventType = "email.canceled"
	EventSent            EventType = "email.sent"
	EventFailed          EventType = "email.failed"
	EventUncertain       EventType = "email.uncertain"
	EventDelivered       EventType = "email.delivered"
	EventDeliveryDelayed EventType = "email.delivery_delayed"
	EventBounced         EventType = "email.bounced"
	// EventReceived: mail reached a hosted mailbox. Only webhooks deliver it;
	// it is no send's event, so the send log never has it.
	EventReceived EventType = "email.received"
)

// DeliveryStatus is what one recipient's mail server reported.
type DeliveryStatus string

// Delivery statuses.
const (
	DeliveryDelivered DeliveryStatus = "delivered"
	DeliveryDeferred  DeliveryStatus = "deferred"
	DeliveryBounced   DeliveryStatus = "bounced"
)

// SendResult is the answer to Send.
type SendResult struct {
	ID string `json:"id"`
	// Status is StatusSent when the mail server took the message, or
	// StatusScheduled for a send with ScheduledAt. On an
	// accepted-but-unconfirmed answer (HTTP 202) it is StatusSent (an earlier
	// attempt with the same idempotency key already went out),
	// StatusScheduled (that attempt is still waiting for its time),
	// StatusProcessing or StatusUncertain, and Warning says what it means.
	Status  SendStatus `json:"status"`
	Subject string     `json:"subject"`
	Error   string     `json:"error,omitempty"`
	// Warning is set on an HTTP 202 answer. Do not send again: the message
	// may already be on its way.
	Warning   string     `json:"warning,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	SentAt    *time.Time `json:"sent_at,omitempty"`
}

// SendSummary is one send as the send log lists it.
type SendSummary struct {
	ID        string     `json:"id"`
	DomainID  string     `json:"domain_id"`
	APIKeyID  string     `json:"api_key_id,omitempty"`
	KeyName   string     `json:"key_name"`
	From      string     `json:"from"`
	To        []string   `json:"to"`
	CC        []string   `json:"cc"`
	BCC       []string   `json:"bcc"`
	Subject   string     `json:"subject"`
	Status    SendStatus `json:"status"`
	Error     string     `json:"error,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	SentAt    *time.Time `json:"sent_at,omitempty"`
	// ScheduledAt is when a send scheduled for later goes (or was to go).
	ScheduledAt *time.Time `json:"scheduled_at,omitempty"`
	Tags        []Tag      `json:"tags"`
	// LastEvent is the type of the send's latest event, or empty before it
	// has one.
	LastEvent EventType `json:"last_event"`
}

// Event is one change in a send's fate.
type Event struct {
	ID         string    `json:"id"`
	EmailID    string    `json:"email_id"`
	Type       EventType `json:"type"`
	Recipient  string    `json:"recipient,omitempty"`
	DSN        string    `json:"dsn,omitempty"`
	Detail     string    `json:"detail,omitempty"`
	OccurredAt time.Time `json:"occurred_at"`
}

// Delivery is what the mail server's log reported for one recipient.
type Delivery struct {
	Recipient  string         `json:"recipient"`
	Status     DeliveryStatus `json:"status"`
	DSN        string         `json:"dsn"`
	Reason     string         `json:"reason"`
	ReportedAt time.Time      `json:"reported_at"`
}

// Send is one send with its events and per-recipient deliveries, as Get
// returns it.
type Send struct {
	SendSummary
	Events     []Event    `json:"events"`
	Deliveries []Delivery `json:"deliveries"`
}

// ListParams filters List and All. The zero value lists everything.
type ListParams struct {
	// LastEvent keeps sends whose latest event is this type; "none" keeps
	// sends without one yet.
	LastEvent EventType
	// KeyID keeps sends made with this API key (its id).
	KeyID string
	// Tag keeps sends carrying this tag.
	Tag *Tag
	// Q matches the subject, the From or any recipient, case-insensitively.
	Q string
	// Limit is the page size, 1 to 100; zero means the server's default (50).
	Limit int
	// Cursor is the NextCursor of the page before.
	Cursor string
}

// ListResult is a page of the send log, newest first.
type ListResult struct {
	Sends []SendSummary `json:"sends"`
	// NextCursor is set when there may be more sends; pass it as
	// ListParams.Cursor for the next page.
	NextCursor string `json:"next_cursor,omitempty"`
}

// BatchResult is the answer to Batch: one item per message, in the order
// they were given.
type BatchResult struct {
	Data []BatchItem `json:"data"`
}

// BatchItem is one message's outcome in a batch: Result when the send route
// would have answered it (Result.Warning is set for what it would have
// answered with HTTP 202), or Error. Exactly one of the two is set.
type BatchItem struct {
	// Index is the message's position in the batch.
	Index  int
	Result *SendResult
	Error  *BatchError
}

// UnmarshalJSON reads an item: {"index", "error": {...}} or {"index", ...the
// send result's fields}.
func (b *BatchItem) UnmarshalJSON(data []byte) error {
	var head struct {
		Index int         `json:"index"`
		Error *BatchError `json:"error"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return err
	}
	*b = BatchItem{Index: head.Index, Error: head.Error}
	if head.Error != nil {
		return nil
	}
	var result SendResult
	if err := json.Unmarshal(data, &result); err != nil {
		return err
	}
	b.Result = &result
	return nil
}

// BatchError is why one message of a batch was not sent. Code is one of the
// Code constants, such as CodeInvalidRequest when the mail server refused it.
type BatchError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// EmailsService sends mail and reads the send log. Reach it as
// Client.Emails.
type EmailsService struct {
	client *Client
}

// Send sends one message. It returns a result on HTTP 200 and on HTTP 202; a
// 202 result carries Warning and must not be sent again. An error answer is
// returned as *Error.
func (s *EmailsService) Send(ctx context.Context, params SendParams, opts ...SendOption) (*SendResult, error) {
	var result SendResult
	if err := s.client.do(ctx, http.MethodPost, "/v1/transactional/send", toWire(params), idempotencyHeader(opts), &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// Batch sends 1 to 100 messages in one request. Every message is checked
// before any is sent (an *Error with status 400 names the first bad one by
// its index), and the whole batch must fit the key's rate a minute and daily
// limit (an *Error with CodeRateLimited and RetryAfter). Then each is sent in
// order and answered on its own in BatchResult.Data: one refused by the mail
// server does not stop the rest.
func (s *EmailsService) Batch(ctx context.Context, params []SendParams, opts ...SendOption) (*BatchResult, error) {
	body := make([]wireSend, 0, len(params))
	for _, p := range params {
		body = append(body, toWire(p))
	}
	var result BatchResult
	if err := s.client.do(ctx, http.MethodPost, "/v1/transactional/send/batch", body, idempotencyHeader(opts), &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// Cancel cancels a send that is still scheduled and returns it with status
// StatusCanceled. A send that is no longer scheduled (already sent, or
// canceled) gets an *Error with CodeConflict (HTTP 409). It needs a
// full-access key.
func (s *EmailsService) Cancel(ctx context.Context, id string) (*SendSummary, error) {
	var send SendSummary
	if err := s.client.do(ctx, http.MethodPost, "/v1/transactional/sends/"+url.PathEscape(id)+"/cancel", nil, nil, &send); err != nil {
		return nil, err
	}
	return &send, nil
}

// Get reads one send with its events and deliveries. It needs a full-access
// key; a sending-only key gets an *Error with CodeForbidden.
func (s *EmailsService) Get(ctx context.Context, id string) (*Send, error) {
	var send Send
	if err := s.client.do(ctx, http.MethodGet, "/v1/transactional/sends/"+url.PathEscape(id), nil, nil, &send); err != nil {
		return nil, err
	}
	return &send, nil
}

// List reads one page of the send log, newest first. It needs a full-access
// key.
func (s *EmailsService) List(ctx context.Context, params ListParams) (*ListResult, error) {
	query := url.Values{}
	if params.LastEvent != "" {
		query.Set("last_event", string(params.LastEvent))
	}
	if params.KeyID != "" {
		query.Set("key_id", params.KeyID)
	}
	if params.Tag != nil {
		query.Set("tag", params.Tag.Name+":"+params.Tag.Value)
	}
	if params.Q != "" {
		query.Set("q", params.Q)
	}
	if params.Limit != 0 {
		query.Set("limit", strconv.Itoa(params.Limit))
	}
	if params.Cursor != "" {
		query.Set("cursor", params.Cursor)
	}
	path := "/v1/transactional/sends"
	if encoded := query.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var page ListResult
	if err := s.client.do(ctx, http.MethodGet, path, nil, nil, &page); err != nil {
		return nil, err
	}
	return &page, nil
}

// All yields every send that matches params, following NextCursor page by
// page. On an error it yields the error once and stops.
//
//	for send, err := range client.Emails.All(ctx, entropost.ListParams{LastEvent: entropost.EventBounced}) {
//		if err != nil {
//			return err
//		}
//		fmt.Println(send.ID, send.To)
//	}
func (s *EmailsService) All(ctx context.Context, params ListParams) iter.Seq2[SendSummary, error] {
	return func(yield func(SendSummary, error) bool) {
		for {
			page, err := s.List(ctx, params)
			if err != nil {
				yield(SendSummary{}, err)
				return
			}
			for _, send := range page.Sends {
				if !yield(send, nil) {
					return
				}
			}
			if page.NextCursor == "" {
				return
			}
			params.Cursor = page.NextCursor
		}
	}
}
