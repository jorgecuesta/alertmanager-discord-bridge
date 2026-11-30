# Security Policy

## Supported versions

Only the latest minor release receives security fixes. Upgrade to the latest
release before reporting.

## Reporting a vulnerability

Please do not open a public issue. Report vulnerabilities privately through
[GitHub Security Advisories](https://github.com/jorgecuesta/alertmanager-discord-bridge/security/advisories/new).

Include the affected version, a description of the issue and steps to
reproduce it. You will get an acknowledgement as soon as possible, and a fix
and advisory will be coordinated with you before public disclosure.

## Scope notes

- Discord webhook URLs and the auth token are secrets. A bug that makes the
  bridge log, return or forward them is a vulnerability.
- The webhook host allow-list (disabled only by `ALLOW_INSECURE_WEBHOOK_HOST`)
  exists to prevent server-side request forgery through configuration.
