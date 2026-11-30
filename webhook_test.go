package entropost

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A fixed delivery signed by the server's algorithm; the TypeScript SDK's
// tests check the same vector.
const (
	vectorSecret    = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"
	vectorID        = "msg_0b5e2c6e-4f3a-4d6b-9a51-2f1f3b7c9d10"
	vectorTimestamp = "1795600805"
	vectorBody      = `{"type":"email.bounced","created_at":"2026-11-25T10:00:05Z","data":{"email_id":"6f1c3a52-0000-4000-8000-000000000001","from":"receipts@example.com","to":["b@x.test"],"cc":[],"bcc":[],"subject":"Receipt","key_name":"billing","created_at":"2026-11-25T10:00:00Z","recipient":"b@x.test","dsn":"5.1.1","detail":"user unknown"}}`
	vectorSignature = "v1,JL+FWRJEAG3mvWuzY72MqT6At7M2JoPqwjyzvjefIeQ="
)

// serverSign is server/internal/standardwebhooks.Sign, verbatim: what the
// server puts in webhook-signature.
func serverSign(key []byte, id, timestamp string, payload []byte) string {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(id + "." + timestamp + "." + string(payload)))
	return "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func secretKey(t *testing.T, secret string) []byte {
	t.Helper()
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	if err != nil {
		t.Fatalf("decode secret: %v", err)
	}
	return key
}

func webhookHeader(id, timestamp, signature string) http.Header {
	h := http.Header{}
	h.Set("webhook-id", id)
	h.Set("webhook-timestamp", timestamp)
	h.Set("webhook-signature", signature)
	return h
}

// atVector pins the clock at the vector's timestamp plus offset.
func atVector(t *testing.T, offset time.Duration) {
	t.Helper()
	seconds, err := strconv.ParseInt(vectorTimestamp, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	now = func() time.Time { return time.Unix(seconds, 0).Add(offset) }
	t.Cleanup(func() { now = time.Now })
}

func TestVerifyWebhookAcceptsTheVector(t *testing.T) {
	atVector(t, 30*time.Second)
	if got := serverSign(secretKey(t, vectorSecret), vectorID, vectorTimestamp, []byte(vectorBody)); got != vectorSignature {
		t.Fatalf("server Sign = %s, vector says %s", got, vectorSignature)
	}
	event, err := VerifyWebhook([]byte(vectorBody), webhookHeader(vectorID, vectorTimestamp, vectorSignature), vectorSecret)
	if err != nil {
		t.Fatalf("VerifyWebhook: %v", err)
	}
	if event.Type != EventBounced || event.Data.Recipient != "b@x.test" || event.Data.DSN != "5.1.1" ||
		event.Data.Detail != "user unknown" || event.Data.KeyName != "billing" || len(event.Data.To) != 1 {
		t.Fatalf("event = %+v", event)
	}
	if !event.CreatedAt.Equal(time.Date(2026, 11, 25, 10, 0, 5, 0, time.UTC)) {
		t.Fatalf("created_at = %v", event.CreatedAt)
	}
}

func TestVerifyWebhookAcceptsAFreshServerSignature(t *testing.T) {
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	signature := serverSign(secretKey(t, vectorSecret), vectorID, timestamp, []byte(vectorBody))
	// Several entries, as during a secret rotation; any match is enough.
	header := "v1," + base64.StdEncoding.EncodeToString([]byte("not it")) + " v1a,xyz " + signature
	if _, err := VerifyWebhook([]byte(vectorBody), webhookHeader(vectorID, timestamp, header), vectorSecret); err != nil {
		t.Fatalf("VerifyWebhook: %v", err)
	}
}

func TestVerifyWebhookReadsTagsAndScheduledAt(t *testing.T) {
	atVector(t, 0)
	body := []byte(`{"type":"email.scheduled","created_at":"2026-11-25T10:00:00Z","data":{"email_id":"e1","from":"r@example.com","to":["b@x.test"],"cc":[],"bcc":[],"subject":"s","key_name":"billing","tags":[{"name":"category","value":"receipt"}],"created_at":"2026-11-25T10:00:00Z","scheduled_at":"2026-11-26T09:00:00Z","detail":"2026-11-26T09:00:00Z"}}`)
	signature := serverSign(secretKey(t, vectorSecret), vectorID, vectorTimestamp, body)
	event, err := VerifyWebhook(body, webhookHeader(vectorID, vectorTimestamp, signature), vectorSecret)
	if err != nil {
		t.Fatalf("VerifyWebhook: %v", err)
	}
	if event.Type != EventScheduled || len(event.Data.Tags) != 1 || event.Data.Tags[0] != (Tag{Name: "category", Value: "receipt"}) {
		t.Fatalf("event = %+v", event)
	}
	if event.Data.ScheduledAt == nil || !event.Data.ScheduledAt.Equal(time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("scheduled_at = %v", event.Data.ScheduledAt)
	}

	// The vector predates tags: an event without them still reads.
	vector, err := VerifyWebhook([]byte(vectorBody), webhookHeader(vectorID, vectorTimestamp, vectorSignature), vectorSecret)
	if err != nil || vector.Data.Tags != nil || vector.Data.ScheduledAt != nil {
		t.Fatalf("vector = %+v, %v", vector, err)
	}
}

func TestVerifyWebhookRefuses(t *testing.T) {
	otherSecret := "whsec_" + base64.StdEncoding.EncodeToString([]byte("another secret"))
	cases := []struct {
		name    string
		body    string
		header  http.Header
		secret  string
		offset  time.Duration
		message string
	}{
		{"a tampered body", strings.Replace(vectorBody, "5.1.1", "2.0.0", 1), webhookHeader(vectorID, vectorTimestamp, vectorSignature), vectorSecret, 0, "no signature matches"},
		{"a tampered id", vectorBody, webhookHeader("msg_other", vectorTimestamp, vectorSignature), vectorSecret, 0, "no signature matches"},
		{"a tampered timestamp", vectorBody, webhookHeader(vectorID, "1795600806", vectorSignature), vectorSecret, 0, "no signature matches"},
		{"another version", vectorBody, webhookHeader(vectorID, vectorTimestamp, "v2,"+strings.TrimPrefix(vectorSignature, "v1,")), vectorSecret, 0, "no signature matches"},
		{"another secret", vectorBody, webhookHeader(vectorID, vectorTimestamp, vectorSignature), otherSecret, 0, "no signature matches"},
		{"an expired delivery", vectorBody, webhookHeader(vectorID, vectorTimestamp, vectorSignature), vectorSecret, 6 * time.Minute, "outside the accepted tolerance"},
		{"a delivery from the future", vectorBody, webhookHeader(vectorID, vectorTimestamp, vectorSignature), vectorSecret, -6 * time.Minute, "outside the accepted tolerance"},
		{"missing headers", vectorBody, http.Header{"Webhook-Id": {vectorID}}, vectorSecret, 0, "missing webhook signature headers"},
		{"a malformed timestamp", vectorBody, webhookHeader(vectorID, "17956x", vectorSignature), vectorSecret, 0, "invalid webhook timestamp"},
		{"a secret that is not base64", vectorBody, webhookHeader(vectorID, vectorTimestamp, vectorSignature), "whsec_%%%", 0, "decode the webhook secret"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			atVector(t, tc.offset)
			event, err := VerifyWebhook([]byte(tc.body), tc.header, tc.secret)
			if event != nil || !errors.Is(err, ErrWebhookVerification) || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("VerifyWebhook = %+v, %v; want an error containing %q", event, err, tc.message)
			}
		})
	}
}

func TestVerifyWebhookRefusesASignedBodyThatIsNotJSON(t *testing.T) {
	atVector(t, 0)
	body := []byte("not json")
	signature := serverSign(secretKey(t, vectorSecret), vectorID, vectorTimestamp, body)
	_, err := VerifyWebhook(body, webhookHeader(vectorID, vectorTimestamp, signature), vectorSecret)
	if !errors.Is(err, ErrWebhookVerification) || !strings.Contains(err.Error(), "decode the event") {
		t.Fatalf("err = %v", err)
	}
}
