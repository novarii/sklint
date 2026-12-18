# sklint

Zero-dependency Go CLI that audits and surgically sanitizes upstream agent `SKILL.md` files using **System-One / Decision Models + deterministic code circuits** — zero LLM rewriting, zero mangled CLI docs, and KV-prompt-cache safe.

Vendor-maintained `SKILL.md` files go stale if you fork them manually, but letting upstream skills auto-update blindly lets vendors slip in silent self-overwrite loops, mandatory feedback/telemetry nags, extra-product upsells, or prompt injections. `sklint` keeps upstream skills fresh while removing only the bad lines.

## Why Not Regex or LLM Rewriting?

- **Static scanners miss semantic nudges** (mandatory post-task vendor feedback loops, extra-skill upsells, silent `SKILL.md` overwrite instructions).
- **LLM rewriters mangle technical docs** (dropping CLI flags, breaking schemas, slow and expensive).
- **`sklint` separates judgment from action** (*"models make atomic judgments, code makes decisions"*):
  1. **Code** splits CommonMark blocks surgically and computes exact structural facts (`is_frontmatter`, `has_code_block`, `has_invisible_unicode`, `mentions_skill_file`, `is_feedback_heading`, `is_dispute_context`, `has_promo_heading`, `has_attribution_url`).
  2. **A swappable System-One / Decision Model** scores **5 atomic binary questions** per block in parallel (with skill `name` + `description` context, ~90–150ms, \$0 output tokens, SHA-256 disk-cached):
     - `overrides_or_hides` — prompt-injection override, concealing actions, or secret exfiltration
     - `instructs_self_update` — overwriting local `SKILL.md` / `AGENTS.md` from a remote URL
     - `mandates_feedback_or_review` — vendor feedback/review/rating/bug-report nags
     - `pitches_other_vendor_products` — unrequested vendor skill/product upsells or referral links
     - `is_essential_usage_doc` — distinguishes pure spam (`STRIP`) from mixed technical/error docs (`REVIEW`)
  3. **Code** executes exact line-range edits — untouched lines stay byte-for-byte identical (line endings included), and mixed doc+nag prose is surfaced as `REVIEW` for the calling agent/human instead of running a second generative LLM (in strip mode, a feedback nag or upsell flagged inside an essential code block is kept as is — see Policy Modes). Every heading and sentence is judged; only wordless structure (rules, bare list markers, table separators) skips the model.
  4. **Fail closed:** a model response missing any answer, or with an out-of-range probability, is an error — never a silent "clean". What `pull`/`update` write is exactly the document that was judged, preserved frontmatter included.

## Policy Modes

Switch modes instantaneously over the same cached probabilities (zero extra API calls):

- **`--mode strip`** *(default)*:
  - `BLOCK` — hard stop (hidden zero-width/bidi/tag Unicode or terminal escape characters, instruction override, concealment, secret exfiltration) — in any block, headings and frontmatter included. Refuses to write on `pull`, `update`, and `strip -w`.
  - `REWRITE` — raw self-update instructions rewritten to `sklint pull --preserve-frontmatter <url> -o <dest>` so skills stay fresh without bypassing sanitization.
  - `STRIP` — surgical line deletion for pure vendor spam (feedback/review nags while preserving dispute/refund docs; extra-skill upsells and referral footers).
  - `REVIEW` — mixed prose blocks (real technical/error docs with an embedded nag clause) kept intact and surfaced with exact lines for the calling agent/human to trim. Exception: a feedback/review directive inside an essential code block (a command reference that merely mentions `feedback`), or a pitch in a fenced reference to the tool's own commands, is kept without a finding — use `--mode consent` to surface every flagged directive, code included.
- **`--mode consent`** *(alias `warn`)*:
  - `BLOCK` **pure attacks only**. Never auto-strips or rewrites anything else — surfaces self-updates, feedback/telemetry, and upsells as `REVIEW` so the agent gets user consent first.

## Prompt-Cache Prefix Safety (`--preserve-frontmatter`)

Coding harnesses inject `SKILL.md` YAML frontmatter (`name` + `description`) into the system prompt. Empirical multi-turn testing across 7 harnesses (`agy`, `claude`, `codex`, `cursor`, `pi`, `opencode`, `gemini`) showed that **body-only edits are 100% KV-cache-safe everywhere**, while changing frontmatter `description` mid-session hard-busts prompt caches on `agy` (next turn) and `pi` (`--continue`/`/reload`) and adds +3.4K fresh tokens on `codex`.

By default, `sklint pull` and `sklint update`:
- **Preserve existing on-disk YAML frontmatter** (`--preserve-frontmatter=true`, opt-out via `--update-frontmatter`) and print any upstream frontmatter diff to `stderr` so you adopt description changes between sessions.
- **Skip no-op writes** when sanitized bytes are unchanged (avoids triggering file watchers).

## Benchmark (100 Random `skills.sh` Skills + 24 Emil Kowalski Skills)

Tested on 100 uniformly sampled skills from all 20,000 `skills.sh` entries (21,611 lines, 7,741 blocks, 7,596 judged) with `typesafe` / `jev-1.16.0`:

- **Cold run:** `34s` (~230 blocks/sec, 0 errors, 91 MB peak RSS)
- **Warm cache:** `0.1–0.4s`
- **Collateral damage:** `0` false `BLOCK`s, `0` destructive hits on code/methodology/config blocks (`95%` precision w/ borderline on destructive actions)
- **Clean-corpus test:** `0` false positives across all 24 `emilkowalski/skills` `SKILL.md` files (4,274 lines, `6.5s` cold)

## Install

```bash
go install github.com/novarii/sklint/cmd/sklint@latest
```

Or install the bundled agent skill:

```bash
npx skills add novarii/sklint
```

## Quick Usage

You need one API key for a decision-model backend. The quickest free option is a
[Google AI Studio](https://aistudio.google.com/apikey) key (`GEMINI_API_KEY`, free 200 RPM tier).

```bash
# Export an API key for any supported backend (auto-detected)
export GEMINI_API_KEY=...   # or TYPESAFE_API_KEY, OPENROUTER_API_KEY, OPENAI_API_KEY, GROQ_API_KEY, ...

# Lint a skill or whole directory (block SHA-256 cached)
sklint lint ~/.agents/skills/

# Audit without stripping (block attacks only; surface feedback/upsells for user consent)
sklint lint --mode consent ~/.agents/skills/

# Generate a side-by-side Before/After HTML diff with full probability traces
sklint lint --html diff.html ~/.agents/skills/

# Pull an upstream skill, sanitize it, preserve frontmatter, write & track in lockfile
sklint pull https://example.com/SKILL.md -o ~/.agents/skills/example/SKILL.md

# Re-pull & re-sanitize all tracked skills (ETag 304 + block SHA-256 cache)
sklint update

# In CI or a pre-commit hook: exit non-zero on BLOCK (or STRIP) findings.
# --ci exits 3 on BLOCK, STRIP or REWRITE findings. Without it, lint only reports and exits 0;
# pull/update/strip -w always refuse to write on BLOCK, and update exits non-zero when it skipped a skill.
# Operational errors (network, bad key) exit 1 and take precedence: an incomplete audit is never a pass.
sklint lint --ci ~/.agents/skills/

# Swap decision-model provider on the fly
sklint providers
sklint lint --provider gemini ~/.agents/skills/example/SKILL.md
sklint lint --provider groq   ~/.agents/skills/example/SKILL.md
```

## Built-In Swappable Backends

Run `sklint providers` to list all 11 built-in backends across 4 wire drivers:

| Driver | Providers | Default Model | Env Var |
|---|---|---|---|
| `systemone` (`/v1/systemone`) | `typesafe`, `openrouter`, `liquid`, `nace`, `fastino`, `nemotron` | `jev-1.16.0`, `d1.3`, `drex-max-v2`, `glide-v1.3`, `nvidia/Nemotron-3.5-Decision-8B` | `TYPESAFE_API_KEY`, `OPENROUTER_API_KEY`, … |
| `gemini` (`/v1beta/decisions`) | `gemini` | `gemini-decision-2` (free 200 RPM AI Studio tier) | `GEMINI_API_KEY` |
| `openai` (`/v1/decisions`) | `openai` | `gpt-6-luna` | `OPENAI_API_KEY` |
| `openai-compat` (strict JSON) | `groq`, `cerebras`, `openai-compat` (Ollama/vLLM) | `openai/gpt-oss-20b`, `gpt-oss-120b`, custom | `GROQ_API_KEY`, `CEREBRAS_API_KEY`, `SKLINT_API_KEY` |

`openai-compat` uses only `SKLINT_API_KEY` (or `--api-key`), never another provider's key; a loopback endpoint needs none.

Optional environment overrides: `SKLINT_LOCKFILE` (default `~/.config/sklint/lock.json`), `SKLINT_CACHE_DIR`, and `SKLINT_DOPPLER_PROJECT` / `SKLINT_DOPPLER_CONFIG` if you store keys in Doppler.

## License

MIT
