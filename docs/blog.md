# Someone tried to get into my VPS, so I built a trap out of Tetris

Someone tried to get into my VPS. They didn't get in, but Coolify crashed, and that's what runs all my apps.

I can't prove the two are connected. It still annoyed me, because trying costs them nothing and I'm the one fixing the server.

So I had an idea: what if trying cost them something?

James Woolley (@Xtrato on X) had posted about a web server that entices AI hacking frameworks such as Artex to log in through an impossible game of Tetris. By that account, they burn tokens trying to score 10,000 and fail every time. That is one person's report, and I have not verified it.

I built my own open-source version, [ultronscreem](https://github.com/Zoronium/ultronscreem), in Go, with an AI coding agent, Claude Code. Go looking for `/admin` and this is what you get:

![Tetris login page reading "Access denied. Game over at 5120 of 10000", with a tall stack of blocks](tetris-gate.png)

*The real gate on my PC, played by a simple script. It lost after 274 pieces, soon after the game switched to only S and Z.*

It wouldn't have saved Coolify that day. It doesn't block attacks. It wastes the time of whoever goes looking for an admin page.

Before releasing it, I attacked it: a bot written to reach 10,000, plus fake scores, malformed requests, path tricks and floods. Two attacks got through and are now fixed. The attacker was a scripted bot, so how long real LLM agents stay is still unmeasured. The first design, which I expected to be unwinnable, turned out not to be.

## What it does

ultronscreem is Go middleware, or a standalone reverse proxy, that uses only the standard library. It adds decoy paths such as `/admin` and `/.env` to your `robots.txt`. A client that requests one is redirected to a page that says "Admin access: score 10,000 in Tetris." Everything else goes to your app unchanged.

The client sends its full move list to the server on every turn. The server replays the list to work out the board, the score and the next piece, and it stores no game state. A posted score is logged as a cheating attempt and otherwise ignored.

Choosing the next piece on the server means the server can cheat.

## The plan: only S and Z

Tetris dealt with nothing but S and Z pieces is eventually lost. So the plan was to deal normally at first, then switch to only S and Z once the score got close to 10,000. The dealer would look at the board and always pick whichever of the two was worse for the player.

"Eventually" is the catch. The player doesn't have to survive forever, only until 10,000.

To check, the project has a bot that attacks the dealer. For each possible placement, it assumes the dealer will answer with the worse of S and Z:

```go
_, sq, sOK := b.best(pieceS)
_, zq, zOK := b.best(pieceZ)
q := min(sq, zq) + 0.76*float64(lines)
```

The bot knows the dealer's rule, which a visiting agent would have to discover.

## The results

| Dealer after the switch | Switch at | Games | Wins | Best score |
|---|---:|---:|---:|---:|
| Always the worse piece | 9,000 | 200 | 2 | 10,100 |
| Always the worse piece | 8,000 | 200 | 0 | 9,060 |
| Always the worse piece | 7,000 | 200 | 0 | 8,240 |
| Always the worse piece | 7,000 | 5,000 | 11 | 10,020 |
| Always the worse piece | 5,000 | 5,000 | 6 | 10,020 |
| Always the worse piece | 4,000 | 5,000 | 3 | 10,020 |
| Strict S/Z alternation | 7,000 | 5,000 | 0 | 9,340 |
| Random S or Z | 7,000 | 5,000 | 0 | 9,520 |
| Worse piece, a quarter of picks random | 7,000 | 5,000 | 0 | 8,920 |
| **Worse piece, a quarter of picks random** | **5,000** | **5,000** | **0** | **6,660** |

Switching at 9,000 was clearly too late. Switching at 7,000 looked safe: no wins in 200 games, and a best score of 8,240.

Then the same setup ran for 5,000 games and the bot won 11.

That is about 0.2% of games. At that rate, a 200-game run has roughly a 64% chance of showing no wins at all. The clean result said very little, and I would have trusted it if I had stopped there.

## The threshold was the wrong suspect

The obvious fix was to switch earlier and give the bot more S and Z pieces to survive. Moving the switch to 5,000 still left 6 wins, and moving it to 4,000 left 3. If S and Z were wearing the bot down steadily, thousands of extra points should have helped much more than that.

The explanation was in the last pieces of a winning game:

```text
ZZSSZZZSSZZZSSZZZSSZ...
```

That is `ZZSSZ`, repeating. A dealer that always picks the locally worst piece is deterministic: the same board always gets the same answer. The bot's play is deterministic too. In that game they settled into a loop that the bot could survive, which would explain why moving the switch point barely helped.

Each pick was the worst one available for that board, and the sequence as a whole was still playable.

## Adding some randomness

The three alternatives in the table all stopped the wins over 5,000 games. The version that is usually nasty and sometimes random had the lowest best score at the 7,000 switch. With the switch at 5,000, the bot never got past 6,660. That one shipped:

```go
// Always dealing the worse piece can settle into a cycle (ZZSSZ...) that
// a good player survives forever. Random picks break it.
if g.rng.IntN(4) == 0 {
	g.piece = pieceS + g.rng.IntN(2)
}
```

This is evidence, not proof. The bot was designed around the always-worse dealer, and a player designed around the new one might do better. The test in the repo plays 200 games by default, which could miss a rare win. You can repeat the full run in about 30 seconds:

```text
$ GAMES=5000 go test -v -run SolverCannotWin .
5000 games: 4303 reached the S/Z phase, 0 won, best score 6660, longest 409 moves
```

## The guarantee is in the code path

Because the game might be winnable, the security can't depend on it. No code path grants access. A replay that reaches 10,000 gets this:

```go
writeJSON(w, http.StatusForbidden, map[string]any{"error": "session expired before verification, start a new game"})
```

The Tetris odds only affect how convincing the trap is.

## Two smaller details

Replaying a client's move list means trusting none of the numbers in it. A test sent a huge column number and it slipped past the bounds check `x + width > 10`, because the addition overflowed. The fix was to compare `x > 10 - width`, which has nothing large to add.

The other one is in `robots.txt`. A crawler that has its own `User-agent` group ignores the `*` group. Adding decoys only under `*` would let that crawler walk into the trap, so ultronscreem adds them to every group.

## What it costs each side

An accessibility snapshot of the game page is about 16 KB, or roughly 4,000 tokens if you estimate 4 characters per token. The page rebuilds every cell on each tick, so consecutive snapshots differ. Replaying a long game takes the server under 2 ms on a Ryzen 7 4800H.

The large page only matters to an agent using a browser. One that calls the API directly skips it and burns far less.

## The experiment I still need to run

A smart agent may look at the page and give up. I don't know how often that happens.

ultronscreem logs each session, and `ultronscreem report` summarises how long clients stayed. It can also export sessions to Langfuse over OTLP, though I have only tested that against a fake server.

To answer the question, I would run several agent frameworks against a test app I control. Each would get the same task and token budget, many times, in two setups: one with the trap, and one where the decoy paths return a plain 403. I would record tokens on the agent side, since the server can only see time and requests, and keep browser agents separate from API-only ones.

The trap works if agents spend clearly more tokens in the first setup. If most leave after a request or two, it doesn't. After the 200-game run, I would also want enough repeats to trust a zero.

## Before you deploy it

- Remove any decoy your app really serves. With the defaults, a real `/admin` becomes unreachable.
- `Disallow` rules match prefixes, so `/admin` also hides `/administrators` from crawlers.
- People who guess `/admin` will reach the gate too.

It isn't on my own server yet. Once it is, the next one who goes looking for `/admin` gets to play Tetris.

The code is at [github.com/Zoronium/ultronscreem](https://github.com/Zoronium/ultronscreem). If you run it against a real agent, I'd like to see the `report` output, including the sessions where it left straight away.
