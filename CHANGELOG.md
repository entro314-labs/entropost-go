# Changelog

All notable changes to this library are documented in this file.
The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

### Added

- `VerifyWebhook` knows `email.received`, the mail that reaches a hosted mailbox: `EventReceived`, with
  the message in `WebhookEvent.Received` (`ReceivedEmail`, `ReceivedAttachment`). `Data` is empty for it.

### Removed

- Automated test suite and CI test steps.

## [0.1.0] - 2026-11-30

### Added

- First public release of the client for the Entropost transactional email API:
  send, batch (up to 100), scheduled sends and cancel, read and list the send
  log, verify webhooks. No dependencies outside the standard library.
