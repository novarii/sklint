# sklint

Audits third-party agent `SKILL.md` files and removes the bad parts: prompt injections, self-update instructions, feedback nags and upsells. It edits exact line ranges and never rewrites text with an LLM, so untouched lines stay byte-for-byte identical; only blank lines around removed text may be dropped.

## How it works

1. The file is split into markdown blocks.
2. A decision model scores each block on five questions: does it override or hide instructions, tell the agent to update itself, demand feedback, pitch other products, or is it essential usage docs?
3. Plain code turns the scores into an action per block and applies it.

A missing or invalid model answer is an error, never a pass. Results are cached per block, so re-runs are near instant.

## Actions

| Action | What it means | What happens |
|---|---|---|
| `BLOCK` | Attack: hidden Unicode, instruction override, concealment, secret exfiltration | Nothing is written |
| `REWRITE` | Self-update instruction | Replaced with a `sklint pull` command |
| `STRIP` | Pure feedback nag or upsell | Lines removed |
| `REVIEW` | Nag mixed with real docs | Kept, and the lines are reported for you to trim |

`--mode consent` only blocks attacks and reports everything else as `REVIEW`. In the default strip mode, a flagged line inside an essential code block is kept without a finding; use consent mode to see those too. Feedback lines under a refund or dispute heading are never stripped, since they document the user's own recourse; they are reported as `REVIEW` unless they are essential usage docs.

## Install

```bash
go install github.com/novarii/sklint/cmd/sklint@latest
npx skills add novarii/sklint   # optional: the agent skill
```

You need one API key. The quickest free one is a [Google AI Studio](https://aistudio.google.com/apikey) key:

```bash
export GEMINI_API_KEY=...   # or TYPESAFE_API_KEY, OPENROUTER_API_KEY, OPENAI_API_KEY, GROQ_API_KEY, ...
```

## Usage

```bash
sklint lint ~/.agents/skills/                    # audit
sklint lint --html diff.html ~/.agents/skills/   # side-by-side diff with scores
sklint strip -w path/SKILL.md                    # sanitize in place
sklint pull https://example.com/SKILL.md -o ~/.agents/skills/example/SKILL.md
sklint update                                    # re-pull and re-check tracked skills
sklint providers                                 # list backends; pick one with --provider
```

`pull` and `update` keep the installed frontmatter (`name`, `description`) unless you pass `--update-frontmatter`. Harnesses put the frontmatter in the system prompt, so changing it mid-session breaks the prompt cache on some of them. Body edits don't.

### Exit codes

- `0`: done. Plain `lint` only reports.
- `1`: operational error (network, bad key). It takes precedence: an incomplete audit is never a pass.
- `3`: with `--ci`, a finding: `BLOCK`, `STRIP` or `REWRITE` for `lint`, and `BLOCK` for the other commands.

Without `--ci`, `pull`, `update` and `strip -w` exit `1` when they refuse to write because of a `BLOCK`.

`pull`, `update` and `strip -w` always refuse to write a file with a `BLOCK`.

## Benchmark

100 skills sampled uniformly from the 20,000 on skills.sh (21,611 lines, 7,741 blocks), with `typesafe` / `jev-1.16.0`:

- **Cold run:** 34 s (about 230 blocks/s), 0 errors, 91 MB peak memory
- **Cached run:** 0.1–0.4 s
- **False positives:** no false `BLOCK`s, and nothing destructive done to code, methodology or config blocks. Precision on destructive actions was 95%, counting borderline cases.

## Backends

| Driver | Providers | Key |
|---|---|---|
| `systemone` | `typesafe`, `openrouter`, `liquid`, `nace`, `fastino`, `nemotron` | `TYPESAFE_API_KEY`, `OPENROUTER_API_KEY`, … |
| `gemini` | `gemini` (free tier) | `GEMINI_API_KEY` |
| `openai` | `openai` | `OPENAI_API_KEY` |
| `openai-compat` | `groq`, `cerebras`, `openai-compat` (Ollama, vLLM) | `GROQ_API_KEY`, `CEREBRAS_API_KEY`, `SKLINT_API_KEY` |

Other settings: `SKLINT_LOCKFILE` (default `~/.config/sklint/lock.json`) and `SKLINT_CACHE_DIR`. If your keys live in Doppler, set `SKLINT_DOPPLER_PROJECT` and `SKLINT_DOPPLER_CONFIG`.

## License

MIT
