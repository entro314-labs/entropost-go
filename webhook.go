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

// WebhookEvent is the body of a webhook delivery.
type WebhookEvent struct {
	Type      EventType        `json:"type"`
	CreatedAt time.Time        `json:"created_at"`
	Data      WebhookEventData `json:"data"`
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
