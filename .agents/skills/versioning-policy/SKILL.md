---
name: versioning-policy
description: Enforce semantic version bumps in internal/version/version.go whenever server, gRPC protocol, or remote node code changes so incompatible nodes are detected and auto-updated.
---

# Squisharr Versioning Policy

Squisharr uses a single authoritative semantic version in `internal/version/version.go` (`var Version = "x.y.z"`), shared by both the central `squisharr` server and the `squisharr-node` worker binaries.

## When to Bump `version.Version`

Always bump `Version` in `internal/version/version.go` **before** rebuilding Docker images or pushing changes when any of the following are modified:

1. **Patch bump (`x.y.Z`)**:
   - Bug fixes, metrics changes, or internal behavior updates in `cmd/squisharr-node/**`, `internal/nodegrpc/**`, or `internal/metrics/**`.
   - Any server/UI fix that should be reflected in `/api/health` and the UI version badge.
2. **Minor bump (`x.Y.0`)**:
   - New gRPC protocol fields/RPCs, new remote node capabilities or settings (e.g. startup/tray modes, auto-update behavior), or significant scheduler/UI features.
3. **Major bump (`X.0.0`)**:
   - Breaking protocol, database schema, or API changes.

## Mandatory Node-Change Rule

- Because `version.IsCompatible(nodeVersion)` requires an exact match between `squisharr` and `squisharr-node`, **any change affecting `cmd/squisharr-node` or `internal/nodegrpc` MUST bump `Version`**.
- Failing to bump `Version` prevents the server from flagging outdated remote nodes as `Incompatible` and prevents automatic node updates from triggering on reconnect/heartbeat.

## Checklist

1. Update `var Version` in `internal/version/version.go`.
2. Update any mocked E2E version strings in `web/e2e/squisharr.spec.ts` if needed.
3. Run `go test -count=1 ./...`.
4. Rebuild and restart Docker (`docker compose ... up -d --build`) so the new `squisharr-node` binaries are compiled into `/usr/local/share/squisharr/downloads`.
5. Run Playwright E2E tests locally only for large UI/protocol changes (`scripts/run-e2e.ps1`); GitHub Actions runs the full E2E suite on every push. Commit + push.
