package entropost

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// WebhookTolerance is how far a delivery's webhook-timestamp may be from now
// before it is refused as a possible replay.
const WebhookTolerance = 5 * time.Minute

// ErrWebhookVerification is wrapped by every error VerifyWebhook returns, so
// errors.Is(err, ErrWebhookVerification) tells a refused delivery apart.
var ErrWebhookVerification = errors.New("entropost: webhook verification failed")

// now is the clock VerifyWebhook checks timestamps against; tests replace it.
var now = time.Now

// WebhookEventData is what a webhook delivery says about the send.
type WebhookEventData struct {
	EmailID   string    `json:"email_id"`
	From      string    `json:"from"`
	To        []string  `json:"to"`
	CC        []string  `json:"cc"`
	BCC       []string  `json:"bcc"`
	Subject   string    `json:"subject"`
	KeyName   string    `json:"key_name"`
	CreatedAt time.Time `json:"created_at"`
	// Tags are the send's own labels.
	Tags []Tag `json:"tags"`
	// ScheduledAt is set for a send that was scheduled for later.
	ScheduledAt *time.Time `json:"scheduled_at,omitempty"`
	// Recipient is the recipient a delivery event is about.
	Recipient string `json:"recipient,omitempty"`
	// DSN is the mail server's status code for that recipient.
	DSN string `json:"dsn,omitempty"`
	// Detail is the mail server's reply, or the error a failed or uncertain
	// send met.
	Detail string `json:"detail,omitempty"`
}

// ReceivedAttachment is a file that came with a received message.
type ReceivedAttachment struct {
	ID          string `json:"id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	SizeBytes   int64  `json:"size_bytes"`
}

// ReceivedEmail is what an EventReceived delivery says about the message. The
// sender is whoever the message says it is; treat its text as a stranger's.
type ReceivedEmail struct {
	EmailID string `json:"email_id"`
	// Mailbox is the hosted mailbox the endpoint listens to.
	Mailbox string `json:"mailbox"`
	// Recipients is where the message was delivered, with what follows the
	// "+". It is right for forwarded mail too, where To names someone else.
	Recipients []string `json:"recipients"`
	From       string   `json:"from"`
	FromName   string   `json:"from_name"`
	To         []string `json:"to"`
	CC         []string `json:"cc"`
	Subject    string   `json:"subject"`
	MessageID  string   `json:"message_id,omitempty"`
	// Text is the text part, or the HTML read as lines.
	Text string `json:"text"`
	// TextTruncated says the text was longer than the server sends.
	TextTruncated bool                 `json:"text_truncated"`
	Attachments   []ReceivedAttachment `json:"attachments"`
	ReceivedAt    time.Time            `json:"received_at"`
}

// WebhookEvent is the body of a webhook delivery. An EventReceived delivery
// is about a message, not a send: Received is set and Data is empty. For every
// other type Received is nil.
type WebhookEvent struct {
	Type      EventType
	CreatedAt time.Time
	Data      WebhookEventData
	Received  *ReceivedEmail
}

type webhookEnvelope struct {
	Type      EventType       `json:"type"`
	CreatedAt time.Time       `json:"created_at"`
	Data      json.RawMessage `json:"data"`
}

// UnmarshalJSON reads "data" into Received or Data, by the event's type.
func (e *WebhookEvent) UnmarshalJSON(raw []byte) error {
	var envelope webhookEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return err
	}
	*e = WebhookEvent{Type: envelope.Type, CreatedAt: envelope.CreatedAt}
	if len(envelope.Data) == 0 {
		return nil
	}
	if envelope.Type == EventReceived {
		return json.Unmarshal(envelope.Data, &e.Received)
	}
	return json.Unmarshal(envelope.Data, &e.Data)
}

// MarshalJSON writes the event in the shape it was delivered in.
func (e WebhookEvent) MarshalJSON() ([]byte, error) {
	var subject any = e.Data
	if e.Received != nil {
		subject = e.Received
	}
	data, err := json.Marshal(subject)
	if err != nil {
		return nil, err
	}
	return json.Marshal(webhookEnvelope{Type: e.Type, CreatedAt: e.CreatedAt, Data: data})
}

// VerifyWebhook verifies a delivery signed with the Standard Webhooks scheme
// and returns its event.
//
// payload must be the request body exactly as received. The signed content is
// "{webhook-id}.{webhook-timestamp}.{payload}", signed with HMAC-SHA256 under
// the base64-decoded secret (after its "whsec_" prefix); webhook-signature
// holds one or more space-separated "v1,<base64>" entries, any one of which
// may match. A timestamp more than WebhookTolerance from now is refused.
// Every error wraps ErrWebhookVerification.
//
//	payload, err := io.ReadAll(r.Body)
//	…
//	event, err := entropost.VerifyWebhook(payload, r.Header, os.Getenv("ENTROPOST_WEBHOOK_SECRET"))
//	if err != nil {
//		http.Error(w, "invalid signature", http.StatusBadRequest)
//		return
//	}
func VerifyWebhook(payload []byte, h http.Header, secret string) (*WebhookEvent, error) {
	id := strings.TrimSpace(h.Get("webhook-id"))
	timestamp := strings.TrimSpace(h.Get("webhook-timestamp"))
	signature := strings.TrimSpace(h.Get("webhook-signature"))
	if id == "" || timestamp == "" || signature == "" {
		return nil, fmt.Errorf("%w: missing webhook signature headers", ErrWebhookVerification)
	}
	seconds, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid webhook timestamp: %w", ErrWebhookVerification, err)
	}
	if delta := now().Sub(time.Unix(seconds, 0)); delta > WebhookTolerance || delta < -WebhookTolerance {
		return nil, fmt.Errorf("%w: webhook timestamp is outside the accepted tolerance", ErrWebhookVerification)
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(strings.TrimSpace(secret), "whsec_"))
	if err != nil {
		return nil, fmt.Errorf("%w: decode the webhook secret: %w", ErrWebhookVerification, err)
	}

	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + timestamp + "."))
	mac.Write(payload)
	expected := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	verified := false
	for entry := range strings.FieldsSeq(signature) {
		version, value, found := strings.Cut(entry, ",")
		if found && version == "v1" && hmac.Equal([]byte(expected), []byte(value)) {
			verified = true
			break
		}
	}
	if !verified {
		return nil, fmt.Errorf("%w: no signature matches", ErrWebhookVerification)
	}

	var event WebhookEvent
	if err := json.Unmarshal(payload, &event); err != nil {
		return nil, fmt.Errorf("%w: decode the event: %w", ErrWebhookVerification, err)
	}
	return &event, nil
}
