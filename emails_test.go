package entropost

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

const testKey = "eptx_abababababababababababababababababababababababababababababababab"

type recorded struct {
	Method string
	URL    string
	Header http.Header
	Body   string
}

// serve answers each request with the next of answers and records it.
func serve(t *testing.T, answers ...func(http.ResponseWriter)) (*Client, *[]recorded) {
	t.Helper()
	var seen []recorded
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		seen = append(seen, recorded{Method: r.Method, URL: r.URL.RequestURI(), Header: r.Header.Clone(), Body: string(body)})
		if len(answers) == 0 {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		answer := answers[0]
		answers = answers[1:]
		answer(w)
	}))
	t.Cleanup(server.Close)
	return NewClient(testKey, WithBaseURL(server.URL+"/"), WithHTTPClient(server.Client())), &seen
}

func reply(status int, body string, headers ...string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		for i := 0; i+1 < len(headers); i += 2 {
			w.Header().Set(headers[i], headers[i+1])
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

const sendAnswer = `{"id":"6f1c3a52-0000-4000-8000-000000000001","status":"sent","subject":"Receipt","created_at":"2026-11-25T10:00:00Z","sent_at":"2026-11-25T10:00:01Z"}`

func assertJSON(t *testing.T, got, want string) {
	t.Helper()
	var gotValue, wantValue any
	if err := json.Unmarshal([]byte(got), &gotValue); err != nil {
		t.Fatalf("decode %q: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &wantValue); err != nil {
		t.Fatalf("decode %q: %v", want, err)
	}
	if !reflect.DeepEqual(gotValue, wantValue) {
		t.Fatalf("body\n got %s\nwant %s", got, want)
	}
}

func TestSendPostsTheWireBody(t *testing.T) {
	client, seen := serve(t, reply(http.StatusOK, sendAnswer))
	replyTo := Address{Email: "help@example.com", Name: "Help"}
	result, err := client.Emails.Send(context.Background(), SendParams{
		From:    ParseAddress("Example <receipts@example.com>"),
		To:      []Address{ParseAddress(`"Ada L." <a@example.org>`), {Email: "b@example.org"}},
		BCC:     []Address{{Email: "audit@example.com"}},
		ReplyTo: &replyTo,
		Subject: "Receipt",
		Text:    "Thanks",
		Attachments: []Attachment{
			{Filename: "a.bin", Content: []byte{0, 1, 2, 255}, ContentType: "application/octet-stream"},
			{Filename: "b.txt", Content: []byte("hi")},
		},
	}, WithIdempotencyKey("order-42"))
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if result.ID != "6f1c3a52-0000-4000-8000-000000000001" || result.Status != StatusSent || result.Warning != "" {
		t.Fatalf("result = %+v", result)
	}
	if result.SentAt == nil || !result.SentAt.Equal(time.Date(2026, 11, 25, 10, 0, 1, 0, time.UTC)) {
		t.Fatalf("sent_at = %v", result.SentAt)
	}

	request := (*seen)[0]
	if request.Method != http.MethodPost || request.URL != "/v1/transactional/send" {
		t.Fatalf("request = %s %s", request.Method, request.URL)
	}
	for name, want := range map[string]string{
		"Authorization":   "Bearer " + testKey,
		"Idempotency-Key": "order-42",
		"Content-Type":    "application/json",
	} {
		if got := request.Header.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	assertJSON(t, request.Body, `{
		"from":{"email":"receipts@example.com","name":"Example"},
		"to":[{"email":"a@example.org","name":"Ada L."},{"email":"b@example.org"}],
		"bcc":[{"email":"audit@example.com"}],
		"reply_to":{"email":"help@example.com","name":"Help"},
		"subject":"Receipt",
		"text":"Thanks",
		"attachments":[
			{"filename":"a.bin","content_type":"application/octet-stream","content_base64":"AAEC/w=="},
			{"filename":"b.txt","content_base64":"aGk="}
		]}`)
}

func TestSendLeavesUnsetFieldsOut(t *testing.T) {
	client, seen := serve(t, reply(http.StatusOK, sendAnswer))
	_, err := client.Emails.Send(context.Background(), SendParams{
		From: Address{Email: "a@example.com"}, CC: []Address{{Email: "c@example.org"}}, Subject: "s", HTML: "<p>x</p>",
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	request := (*seen)[0]
	if _, ok := request.Header["Idempotency-Key"]; ok {
		t.Fatal("Idempotency-Key sent without being asked for")
	}
	assertJSON(t, request.Body, `{"from":{"email":"a@example.com"},"cc":[{"email":"c@example.org"}],"subject":"s","html":"<p>x</p>"}`)
}

func TestSendScheduledWithTags(t *testing.T) {
	client, seen := serve(t, reply(http.StatusOK,
		`{"id":"s1","status":"scheduled","subject":"s","created_at":"2026-11-25T10:00:00Z"}`))
	at := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	result, err := client.Emails.Send(context.Background(), SendParams{
		From: Address{Email: "a@example.com"}, To: []Address{{Email: "b@example.org"}}, Subject: "s", Text: "t",
		Tags:        []Tag{{Name: "category", Value: "receipt"}, {Name: "order", Value: "1042"}},
		ScheduledAt: &at,
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if result.Status != StatusScheduled || result.SentAt != nil {
		t.Fatalf("result = %+v", result)
	}
	assertJSON(t, (*seen)[0].Body, `{"from":{"email":"a@example.com"},"to":[{"email":"b@example.org"}],"subject":"s","text":"t",
		"tags":[{"name":"category","value":"receipt"},{"name":"order","value":"1042"}],
		"scheduled_at":"2026-11-26T09:00:00Z"}`)
}

func TestBatch(t *testing.T) {
	client, seen := serve(t, reply(http.StatusOK, `{"data":[
		{"index":0,"id":"s1","status":"sent","subject":"one","created_at":"2026-11-25T10:00:00Z","sent_at":"2026-11-25T10:00:01Z"},
		{"index":1,"error":{"code":"invalid_request","message":"the mail server refused the message"}},
		{"index":2,"id":"s3","status":"uncertain","subject":"three","warning":"the mail server did not confirm","created_at":"2026-11-25T10:00:02Z"}
	]}`))
	message := func(subject string) SendParams {
		return SendParams{From: Address{Email: "a@example.com"}, To: []Address{{Email: "b@example.org"}}, Subject: subject, Text: "t"}
	}
	tagged := message("three")
	tagged.Tags = []Tag{{Name: "batch", Value: "77"}}
	result, err := client.Emails.Batch(context.Background(), []SendParams{message("one"), message("two"), tagged}, WithIdempotencyKey("import-77"))
	if err != nil {
		t.Fatalf("Batch: %v", err)
	}

	request := (*seen)[0]
	if request.Method != http.MethodPost || request.URL != "/v1/transactional/send/batch" || request.Header.Get("Idempotency-Key") != "import-77" {
		t.Fatalf("request = %s %s %v", request.Method, request.URL, request.Header)
	}
	assertJSON(t, request.Body, `[
		{"from":{"email":"a@example.com"},"to":[{"email":"b@example.org"}],"subject":"one","text":"t"},
		{"from":{"email":"a@example.com"},"to":[{"email":"b@example.org"}],"subject":"two","text":"t"},
		{"from":{"email":"a@example.com"},"to":[{"email":"b@example.org"}],"subject":"three","text":"t","tags":[{"name":"batch","value":"77"}]}
	]`)

	if len(result.Data) != 3 {
		t.Fatalf("items = %+v", result.Data)
	}
	first, second, third := result.Data[0], result.Data[1], result.Data[2]
	if first.Index != 0 || first.Error != nil || first.Result == nil || first.Result.ID != "s1" || first.Result.Status != StatusSent || first.Result.SentAt == nil {
		t.Fatalf("item 0 = %+v (result %+v)", first, first.Result)
	}
	if second.Index != 1 || second.Result != nil || second.Error == nil ||
		*second.Error != (BatchError{Code: CodeInvalidRequest, Message: "the mail server refused the message"}) {
		t.Fatalf("item 1 = %+v", second)
	}
	if third.Index != 2 || third.Error != nil || third.Result == nil || third.Result.Status != StatusUncertain || third.Result.Warning == "" {
		t.Fatalf("item 2 = %+v (result %+v)", third, third.Result)
	}
}

func TestBatchRefusedAsAWhole(t *testing.T) {
	client, _ := serve(t, reply(http.StatusTooManyRequests,
		`{"error":{"code":"rate_limited","message":"rate limit exceeded for this API key"}}`, "Retry-After", "42"))
	_, err := client.Emails.Batch(context.Background(), []SendParams{{From: Address{Email: "a@example.com"}, To: []Address{{Email: "b@example.org"}}, Subject: "s", Text: "t"}})
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Code != CodeRateLimited || apiErr.RetryAfter != 42*time.Second {
		t.Fatalf("err = %v", err)
	}
}

func TestCancel(t *testing.T) {
	client, seen := serve(t,
		reply(http.StatusOK, `{"id":"a/b","domain_id":"d","key_name":"billing","from":"r@example.com","to":["b@x.test"],"cc":[],"bcc":[],
			"subject":"s","status":"canceled","created_at":"2026-11-25T10:00:00Z","scheduled_at":"2026-11-26T09:00:00Z",
			"tags":[{"name":"category","value":"receipt"}],"last_event":"email.canceled"}`),
		reply(http.StatusConflict, `{"error":{"code":"conflict","message":"only a send that is still scheduled can be canceled"}}`),
	)
	send, err := client.Emails.Cancel(context.Background(), "a/b")
	if err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if got := (*seen)[0]; got.Method != http.MethodPost || got.URL != "/v1/transactional/sends/a%2Fb/cancel" || got.Body != "" {
		t.Fatalf("request = %+v", got)
	}
	if send.Status != StatusCanceled || send.LastEvent != EventCanceled ||
		send.ScheduledAt == nil || !send.ScheduledAt.Equal(time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)) ||
		!reflect.DeepEqual(send.Tags, []Tag{{Name: "category", Value: "receipt"}}) {
		t.Fatalf("send = %+v", send)
	}

	_, err = client.Emails.Cancel(context.Background(), "a/b")
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusConflict || apiErr.Code != CodeConflict {
		t.Fatalf("err = %v", err)
	}
}

func TestSendReturnsA202WithItsWarning(t *testing.T) {
	client, _ := serve(t, reply(http.StatusAccepted,
		`{"id":"x","status":"uncertain","subject":"s","warning":"the mail server did not confirm","created_at":"2026-11-25T10:00:00Z"}`))
	result, err := client.Emails.Send(context.Background(), SendParams{From: Address{Email: "a@example.com"}, To: []Address{{Email: "b@example.org"}}, Subject: "s", Text: "t"})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if result.Status != StatusUncertain || result.Warning != "the mail server did not confirm" || result.SentAt != nil {
		t.Fatalf("result = %+v", result)
	}
}

func TestErrorAnswers(t *testing.T) {
	cases := []struct {
		name   string
		answer func(http.ResponseWriter)
		want   Error
	}{
		{
			name:   "rate limited with Retry-After",
			answer: reply(http.StatusTooManyRequests, `{"error":{"code":"rate_limited","message":"rate limit exceeded for this API key"}}`, "Retry-After", "30"),
			want:   Error{StatusCode: 429, Code: CodeRateLimited, Message: "rate limit exceeded for this API key", RetryAfter: 30 * time.Second},
		},
		{
			name:   "unknown code kept",
			answer: reply(http.StatusBadRequest, `{"error":{"code":"something_new","message":"nope"}}`),
			want:   Error{StatusCode: 400, Code: "something_new", Message: "nope"},
		},
		{
			name: "not the JSON envelope",
			answer: func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(w, "bad gateway\n")
			},
			want: Error{StatusCode: 502, Code: "unknown_error", Message: "bad gateway"},
		},
		{
			name:   "empty body",
			answer: func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) },
			want:   Error{StatusCode: 503, Code: "unknown_error", Message: "Service Unavailable"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, _ := serve(t, tc.answer)
			_, err := client.Emails.Send(context.Background(), SendParams{From: Address{Email: "a@example.com"}, To: []Address{{Email: "b@example.org"}}, Subject: "s", Text: "t"})
			var apiErr *Error
			if !errors.As(err, &apiErr) {
				t.Fatalf("err = %v, want *Error", err)
			}
			if *apiErr != tc.want {
				t.Fatalf("err = %+v, want %+v", *apiErr, tc.want)
			}
			if !strings.Contains(err.Error(), tc.want.Message) {
				t.Fatalf("Error() = %q", err.Error())
			}
		})
	}
}

func TestGet(t *testing.T) {
	detail := `{"id":"a/b","domain_id":"d","key_name":"billing","from":"r@example.com","to":["b@x.test"],"cc":[],"bcc":[],
		"subject":"s","status":"sent","created_at":"2026-11-25T10:00:00Z","last_event":"email.bounced",
		"events":[{"id":"e1","email_id":"a/b","type":"email.bounced","recipient":"b@x.test","dsn":"5.1.1","detail":"user unknown","occurred_at":"2026-11-25T10:00:05Z"}],
		"deliveries":[{"recipient":"b@x.test","status":"bounced","dsn":"5.1.1","reason":"user unknown","reported_at":"2026-11-25T10:00:05Z"}]}`
	client, seen := serve(t, reply(http.StatusOK, detail))
	send, err := client.Emails.Get(context.Background(), "a/b")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got := (*seen)[0]; got.Method != http.MethodGet || got.URL != "/v1/transactional/sends/a%2Fb" || got.Body != "" {
		t.Fatalf("request = %+v", got)
	}
	if send.ID != "a/b" || send.LastEvent != EventBounced || len(send.Events) != 1 || send.Events[0].DSN != "5.1.1" ||
		len(send.Deliveries) != 1 || send.Deliveries[0].Status != DeliveryBounced {
		t.Fatalf("send = %+v", send)
	}
}

func TestGetForbiddenForASendingOnlyKey(t *testing.T) {
	client, _ := serve(t, reply(http.StatusForbidden, `{"error":{"code":"forbidden","message":"sending-only key"}}`))
	_, err := client.Emails.Get(context.Background(), "x")
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusForbidden || apiErr.Code != CodeForbidden {
		t.Fatalf("err = %v", err)
	}
}

func TestListQuery(t *testing.T) {
	client, seen := serve(t, reply(http.StatusOK, `{"sends":[]}`), reply(http.StatusOK, `{"sends":[]}`))
	if _, err := client.Emails.List(context.Background(), ListParams{
		LastEvent: EventBounced, KeyID: "k1", Tag: &Tag{Name: "category", Value: "receipt"}, Q: "ada", Limit: 10, Cursor: "c1",
	}); err != nil {
		t.Fatalf("List: %v", err)
	}
	if _, err := client.Emails.List(context.Background(), ListParams{}); err != nil {
		t.Fatalf("List: %v", err)
	}
	if got := (*seen)[0].URL; got != "/v1/transactional/sends?cursor=c1&key_id=k1&last_event=email.bounced&limit=10&q=ada&tag=category%3Areceipt" {
		t.Fatalf("url = %s", got)
	}
	if got := (*seen)[1].URL; got != "/v1/transactional/sends" {
		t.Fatalf("url = %s", got)
	}
}

func TestAllFollowsNextCursor(t *testing.T) {
	client, seen := serve(t,
		reply(http.StatusOK, `{"sends":[{"id":"1"},{"id":"2"}],"next_cursor":"c2"}`),
		reply(http.StatusOK, `{"sends":[{"id":"3"}],"next_cursor":"c3"}`),
		reply(http.StatusOK, `{"sends":[]}`),
	)
	var ids []string
	for send, err := range client.Emails.All(context.Background(), ListParams{Q: "x", Limit: 2}) {
		if err != nil {
			t.Fatalf("All: %v", err)
		}
		ids = append(ids, send.ID)
	}
	if !reflect.DeepEqual(ids, []string{"1", "2", "3"}) {
		t.Fatalf("ids = %v", ids)
	}
	var urls []string
	for _, request := range *seen {
		urls = append(urls, request.URL)
	}
	want := []string{
		"/v1/transactional/sends?limit=2&q=x",
		"/v1/transactional/sends?cursor=c2&limit=2&q=x",
		"/v1/transactional/sends?cursor=c3&limit=2&q=x",
	}
	if !reflect.DeepEqual(urls, want) {
		t.Fatalf("urls = %v", urls)
	}
}

func TestAllStopsEarlyAndOnError(t *testing.T) {
	client, seen := serve(t, reply(http.StatusOK, `{"sends":[{"id":"1"},{"id":"2"}],"next_cursor":"c2"}`))
	for send, err := range client.Emails.All(context.Background(), ListParams{}) {
		if err != nil || send.ID != "1" {
			t.Fatalf("first send = %+v", send)
		}
		break
	}
	if len(*seen) != 1 {
		t.Fatalf("requests = %d, want 1", len(*seen))
	}

	client, _ = serve(t, reply(http.StatusUnauthorized, `{"error":{"code":"unauthenticated","message":"bad key"}}`))
	count := 0
	for _, err := range client.Emails.All(context.Background(), ListParams{}) {
		count++
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Code != CodeUnauthenticated {
			t.Fatalf("err = %v", err)
		}
	}
	if count != 1 {
		t.Fatalf("yields = %d, want 1", count)
	}
}

func TestParseAddress(t *testing.T) {
	cases := map[string]Address{
		"a@example.org":                   {Email: "a@example.org"},
		"  a@example.org ":                {Email: "a@example.org"},
		"Ada <a@example.org>":             {Email: "a@example.org", Name: "Ada"},
		`"Lovelace, Ada" <a@example.org>`: {Email: "a@example.org", Name: "Lovelace, Ada"},
		"<a@example.org>":                 {Email: "a@example.org"},
	}
	for input, want := range cases {
		if got := ParseAddress(input); got != want {
			t.Errorf("ParseAddress(%q) = %+v, want %+v", input, got, want)
		}
	}
}

func TestDefaultBaseURL(t *testing.T) {
	var got string
	client := NewClient(testKey, WithHTTPClient(&http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		got = r.URL.String()
		return nil, errors.New("offline")
	})}))
	_, err := client.Emails.List(context.Background(), ListParams{})
	if err == nil || !strings.Contains(err.Error(), "offline") {
		t.Fatalf("err = %v", err)
	}
	if got != "https://api.entropost.com/v1/transactional/sends" {
		t.Fatalf("url = %s", got)
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
