# Entropost Go SDK

A client for the Entropost transactional email API. Standard library only; Go 1.27.4 or newer.

```sh
go get github.com/entro314-labs/entropost-go
```

The import path ends in `entropost-go` but the package is named `entropost`; import it with that
name:

```go
import entropost "github.com/entro314-labs/entropost-go"
```

Releases are tagged `vX.Y.Z`; see [CHANGELOG.md](CHANGELOG.md). Issues and pull requests are welcome
here.

## Send

```go
client := entropost.NewClient(os.Getenv("ENTROPOST_API_KEY")) // eptx_…
// Options: entropost.WithBaseURL("https://api.entropost.com"), entropost.WithHTTPClient(httpClient)

sent, err := client.Emails.Send(ctx, entropost.SendParams{
	From:    entropost.ParseAddress("Example <receipts@example.com>"),
	To:      []entropost.Address{entropost.ParseAddress("Ada <ada@example.org>")},
	Subject: "Your receipt",
	Text:    "Thanks for your order.",
	HTML:    "<p>Thanks for your order.</p>",
	Attachments: []entropost.Attachment{
		{Filename: "receipt.pdf", Content: pdfBytes, ContentType: "application/pdf"},
	},
	Tags: []entropost.Tag{{Name: "category", Value: "receipt"}},
}, entropost.WithIdempotencyKey("receipt-"+orderID))
if err != nil {
	var apiErr *entropost.Error
	if errors.As(err, &apiErr) && apiErr.Code == entropost.CodeRateLimited {
		// apiErr.StatusCode == 429; apiErr.RetryAfter is how long until the key's budget frees
	}
	return err
}
if sent.Warning != "" {
	// HTTP 202: accepted, but not confirmed as sent. Do not send again.
	log.Printf("send %s is %s: %s", sent.ID, sent.Status, sent.Warning)
}
```

Tags (up to 10; names and values of letters, digits, `_` or `-`) filter the send log and ride every
webhook delivery about the send.

## Schedule and cancel

`ScheduledAt` (in the future, at most 30 days ahead) sends the message later. It is checked and the
key's budget spent now; the answer's status is `entropost.StatusScheduled`.

```go
at := time.Now().Add(24 * time.Hour)
scheduled, err := client.Emails.Send(ctx, entropost.SendParams{ /* … */ ScheduledAt: &at})

canceled, err := client.Emails.Cancel(ctx, scheduled.ID) // full-access key; Status == entropost.StatusCanceled
// Once the send is no longer scheduled: *entropost.Error with StatusCode 409, Code entropost.CodeConflict
```

## Batch

Up to 100 messages in one request. Every message is checked before any is sent, and the whole batch
must fit the key's rate and daily limit; then each is sent and answered on its own.

```go
result, err := client.Emails.Batch(ctx, []entropost.SendParams{first, second},
	entropost.WithIdempotencyKey("import-77")) // message i is retried safely as "import-77:i"
if err != nil {
	return err // 400 names the first invalid message; 429 when the batch does not fit the budget
}
for _, item := range result.Data {
	if item.Error != nil {
		log.Printf("message %d: %s: %s", item.Index, item.Error.Code, item.Error.Message)
		continue
	}
	log.Printf("message %d: %s is %s", item.Index, item.Result.ID, item.Result.Status)
}
```

## Read sends (full-access keys)

```go
send, err := client.Emails.Get(ctx, sent.ID) // with Events and Deliveries

page, err := client.Emails.List(ctx, entropost.ListParams{
	LastEvent: entropost.EventBounced,
	Tag:       &entropost.Tag{Name: "category", Value: "receipt"},
	Limit:     100,
})

for send, err := range client.Emails.All(ctx, entropost.ListParams{Q: "ada@example.org"}) {
	if err != nil {
		return err
	}
	fmt.Println(send.ID, send.LastEvent)
}
```

A sending-only key gets an `*entropost.Error` with `StatusCode` 403 and `Code` `forbidden` here.

## Verify webhooks

Pass the raw request body, the request headers and the endpoint's `whsec_…` secret. Deliveries
older or newer than five minutes are refused; every refusal wraps `entropost.ErrWebhookVerification`.

```go
http.HandleFunc("/hooks/entropost", func(w http.ResponseWriter, r *http.Request) {
	payload, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		http.Error(w, "unreadable body", http.StatusBadRequest)
		return
	}
	event, err := entropost.VerifyWebhook(payload, r.Header, os.Getenv("ENTROPOST_WEBHOOK_SECRET"))
	if err != nil {
		http.Error(w, "invalid signature", http.StatusBadRequest)
		return
	}
	switch event.Type {
	case entropost.EventBounced:
		// event.Data.Recipient, event.Data.DSN, event.Data.Detail
	case entropost.EventScheduled:
		// event.Data.ScheduledAt
	case entropost.EventReceived:
		// mail that reached your mailbox: event.Received.Recipients, .From, .Text
	}
	// event.Data.Tags are the send's own labels
	w.WriteHeader(http.StatusNoContent)
})
```

`webhook-id` is the same across retries of one delivery; use it to drop duplicates.
