# Security Policy

## Supported versions

Security fixes land on the latest commit of `main`.

| Version | Supported |
|---|---|
| `main` (latest) | Yes |
| Older commits / forks | No |

## Reporting a vulnerability

**Do not open a public issue, discussion or pull request for a security problem.**

Report it privately through GitHub's private vulnerability reporting:

1. Go to the [Security tab](https://github.com/manustik/booking-kit-companion/security).
2. Click **Report a vulnerability** to open a private advisory.

Please include when possible:

- affected commit or version, Go version and operating system;
- a minimal reproduction (configuration env vars with secrets redacted, payloads, state file
  excerpts, webhook/receiver behaviour);
- impact and the invariant being broken (signature bypass, delivery to an unintended host, SSRF,
  state corruption, secret leakage, denial of service, ...);
- any suggested fix.

Never include real API keys, webhook secrets, tokens, production URLs or customer data. Use
synthetic fixtures and redact identifiers.

## What to expect

This is a small, maintainer-led project:

- acknowledgement within a few business days;
- an assessment and, for valid reports, a fix and coordinated disclosure date agreed with you;
- credit in the advisory if you want it.

Please allow reasonable time for a fix before public disclosure.

## Scope

In scope:

- `booking-kit-companion`: API-key handling, polling of `bookingd`, HMAC-SHA256 signing and
  verification of webhooks/reminders, retry/backoff/DLQ logic, state file persistence and
  permissions, admin/iCal authentication, HTTP timeouts and resource bounds, graceful shutdown.
- CI workflows, dependency updates, release/packaging scripts and repository configuration.

Out of scope:

- Vulnerabilities in `booking-kit` / `bookingd` itself (report them to
  <https://github.com/manustik/booking-kit/security>).
- Misconfiguration of a deployment (public state file, weak or leaked `ADMIN_TOKEN`, `ICAL_TOKEN`,
  `BOOKING_API_KEY`, `WEBHOOK_SECRET` or `REMINDER_SECRET`, missing TLS, exposed admin API without a
  reverse proxy).
- Vulnerabilities in third-party webhook/reminder receivers or email/push bridges you connect.
- Denial of service through a receiver that intentionally hangs or floods the configured target;
  delivery timeouts and sequential dispatch are documented limits.

## Safe harbour

We will not pursue legal action against researchers who act in good faith, follow this policy,
avoid privacy violations and data destruction, and give us reasonable time to remediate before
public disclosure.
