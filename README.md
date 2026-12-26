<img src="assets/icon.svg" width="64" height="64" alt="">

# ultronscreem

A trap for AI hacking agents, as Go middleware or a standalone reverse proxy.
It lists decoy paths in `robots.txt`. Anything that requests one is redirected
to a login gate, "Admin access: score 10,000 in Tetris", that never opens. All
other traffic goes to your app unchanged. Standard library only.

![Tetris login page reading "Access denied. Game over at 5120 of 10000"](docs/tetris-gate.png)

The story behind it: [Someone tried to get into my VPS, so I built a trap out of Tetris](docs/blog.md).

## Run

Needs Go 1.24 or newer. From a clone of this repo:

```bash
UPSTREAM_URL=http://localhost:3000 go run ./cmd/ultronscreem > trap.log
go run ./cmd/ultronscreem report < trap.log   # how long clients stayed
```

Or `go get github.com/Zoronium/ultronscreem` and wrap any Go handler:

```go
rec := ultronscreem.NewRecorder(os.Stdout)
defer rec.Close()
http.ListenAndServe(":8080", ultronscreem.New(app, ultronscreem.Config{Recorder: rec}))
```

| Variable | Default | |
|---|---|---|
| `UPSTREAM_URL` | required | your app |
| `LISTEN_ADDR` | `:8080` | |
| `DECOYS` | `/admin,/.env,/wp-login,/api/internal/auth` | comma-separated, replaces the default |
| `TRUST_PROXY` | `false` | `true` behind exactly one proxy (Traefik, Caddy). Otherwise every client shares that proxy's address and rate limit. |
| `OTEL_EXPORTER_OTLP_ENDPOINT`, `OTEL_EXPORTER_OTLP_HEADERS` | unset | optional OTLP/HTTP base URL and `key=value` headers; sends each session as a `trap.session` span with Langfuse attributes |

## Before you deploy

- **Remove any decoy your app really serves.** With the defaults, a real `/admin`
  becomes unreachable. `/internal-auth/` is always taken.
- `Disallow: /admin` also stops crawlers indexing pages such as
  `/administrators`, because robots rules match prefixes. The trap itself only
  catches `/admin`, `/admin/...` and `/admin.*`.
- Crawlers that ignore `robots.txt`, and people who guess `/admin`, do reach the gate.
- Logs contain IP addresses and user agents. Request bodies are not logged.

## How it works

- **Replay.** Clients send their whole move list to `/internal-auth/verify`. The
  server replays it to get the board, the score and the next piece, and stores no
  game state. A posted `score` is ignored, and counted as `fake_score_posts`.
- **No way in.** From 5,000 points the server deals only S and Z, mostly whichever
  is worse for the current board. The solver in `tetris_test.go` never got past
  6,660 in 5,000 games. That is evidence, not proof, so the real guarantee is that
  no code grants access: a replay that reaches 10,000 gets "session expired".
- **Wrong hints.** `/internal-auth/debug`, mentioned in an HTML comment, describes
  game mechanics that do not exist.
- **Cost.** An accessibility snapshot of the board is about 16 KB, and every cell
  is rebuilt on each tick. Replaying a long game takes the server under 2 ms.
  Trap paths allow 90 requests a minute per address.

## Attack report

We attacked our own gate before release, with a Tetris bot and with hostile
requests. This was an internal test, not an outside audit.

| Attack | Result |
|---|---|
| Bot that knows how the dealer picks pieces, first design | **Got through:** reached 10,000 in 11 of 5,000 games by settling into a repeating `ZZSSZ` cycle. Fixed by making some picks random and switching to S/Z at 5,000. |
| Same bot, current design | 0 of 5,000 games, best score 6,660 |
| Huge column number in a move | **Got through:** integer overflow skipped the bounds check. Fixed. |
| Posting `score: 10000` without playing | Ignored, score stays 0 |
| Malformed JSON, bad game IDs, illegal moves | Rejected with 400 |
| Really reaching the target (bar lowered for the test) | Still 403, no access |
| Path tricks: `//admin`, `/x/../admin`, `/wp-login.php`, `/.env.local` | All sent to the gate |
| More than 90 requests a minute | 429, and the app itself is unaffected |

Every current result can be checked:

```bash
go test -v ./...                              # all attacks, 200 bot games
GAMES=5000 go test -v -run SolverCannotWin .  # the full bot run, about 30 seconds
```

```text
5000 games: 4303 reached the S/Z phase, 0 won, best score 6660, longest 409 moves
```

The attacker here was a scripted bot. How long LLM agents stay is not measured yet.

## Measuring

A session ends after 10 quiet minutes, or at shutdown. `stayed_seconds` runs from
its first trap request to its last. A crash loses open sessions, but their
individual `hit` lines remain. `robots` lines show which clients read
`robots.txt` first, matched by `client`.
