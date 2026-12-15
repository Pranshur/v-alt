# Contributing to V-alt

Thanks for helping. V-alt is small and runs on a Raspberry Pi 2, so changes should stay light.

## Building and testing

- Server: `cd backend && go vet ./... && go test ./...`
- Downloads add-on: `cd vault-downloads && go test ./...`
- Web app: `cd frontend/web && npm ci && npm test && npx vite build` (the build goes into `backend/web`, which the
  server embeds, so build it before running the server or the end-to-end tests).
- End-to-end: `cd frontend/web && node e2e/run.mjs` (needs Chrome and Go; set `CHROME` if Chrome isn't in the
  usual place). It ends with "N passed, M failed". The few timing checks can fail on a busy computer.
- Android app: `app/build.sh` (see `app/signing.properties.example`).

Terms used in the code and the interface are in `GLOSSARY.md`.

## Sending a change

1. Open an issue first for anything larger than a fix, so we can agree on the approach.
2. Keep each pull request to one change, with tests where the code has them.
3. Never include real people's names, real film or series titles, real release names or real site addresses in
   code, tests or screenshots: make them up.
4. Interface text: short labels (one to three words), plain wording, few notifications.
5. Anyone the owner lets in must never be able to see the owner's files, and the owner never sees theirs, only
   their usage. A change that weakens this won't be accepted.

## Sign-off (DCO)

Every commit must be signed off, certifying the [Developer Certificate of Origin](https://developercertificate.org/):
that you wrote the change or otherwise have the right to submit it under V-alt's licence. Add the line with
`git commit -s`:

```
Signed-off-by: Your Name <you@example.com>
```

By contributing, you license your change under the GNU AGPL version 3 (`AGPL-3.0-only`), including the additional
permission for the Google Play services libraries described in `NOTICE.md`.

## Reporting security problems

Please don't open a public issue: see [`SECURITY.md`](SECURITY.md).

## Conduct

Everyone taking part follows the [code of conduct](CODE_OF_CONDUCT.md).
