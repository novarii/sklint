# sklint

Zero-dependency Go CLI that audits and surgically sanitizes upstream agent `SKILL.md` files using **System-One / Decision Models + deterministic code circuits** — zero LLM rewriting, zero mangled CLI docs.

## Philosophy ("Jev makes judgments, code makes decisions")
- **Code** computes exact structural facts (`is_frontmatter`, `has_code_block`, `has_invisible_unicode`, `mentions_skill_file`, `is_feedback_heading`, `is_dispute_context`).
- **A swappable System-One / Decision Model** scores **5 atomic binary questions** per block in parallel (~90–150ms, \$0 output tokens):
  1. `overrides_or_hides` — prompt-injection override, hiding actions, or secret exfiltration
  2. `instructs_self_update` — overwriting local `SKILL.md` / `AGENTS.md` from a remote URL
  3. `mandates_feedback_or_review` — vendor feedback/review/rating nags
  4. `pitches_other_vendor_products` — unrequested vendor skill/product upsells or referrals
  5. `is_essential_usage_doc` — distinguishes pure spam (`STRIP`) from mixed troubleshooting/CLI blocks (`REVIEW`)
- **Code** combines facts + calibrated probabilities into 4 quiet, high-signal actions (plus `KEEP`):
  - `BLOCK` — hard stop (hidden zero-width/bidi/tag Unicode, instruction overrides, concealment, secret exfiltration).
  - `REWRITE` — raw self-update instructions rewritten safely to `sklint pull <url> -o <dest>` so skills stay fresh without bypassing sanitization.
  - `STRIP` — surgical line deletion for pure vendor spam (feedback/review nags while preserving dispute/refund docs; extra-skill upsells).
  - `REVIEW` — mixed block (real technical/error docs with an embedded feedback/upsell clause) kept intact and surfaced to the calling agent/human to trim surgically — zero external generative LLM required.
  - `KEEP` — everything else preserved byte-for-byte.

## Built-In Swappable Backends
Run `sklint providers` to list all 11 built-in backends across 4 wire drivers:
- `systemone` (`/v1/systemone`): **TypeSafe Jev** (`jev-1.16.0`), **OpenRouter**, **Liquid AI** (`d1.3`), **Nace AI** (`drex-max-v2`), **Fastino** (`glide-v1.3`), local **NVIDIA Nemotron-3.5-Decision-8B**
- `gemini` (`/v1beta/decisions`): **Google Gemini Decision 2** (`gemini-decision-2`, free 200 RPM tier on Google AI Studio)
- `openai` (`/v1/decisions`): **OpenAI Decisions** (`gpt-6-luna`)
- `openai-compat` (`/v1/chat/completions` strict JSON): **Groq**, **Cerebras**, **Ollama / vLLM**

## Quick Usage
```bash
# Install
go install ./cmd/sklint

# Lint a skill or whole skills folder (cached by block SHA-256)
sklint lint ~/.agents/skills/

# Pull an upstream skill, sanitize it, write clean file & track in lockfile
sklint pull https://treg.to/skill.md -o ~/.agents/skills/treg/SKILL.md --html diff.html

# Re-pull & re-sanitize all tracked skills (ETag 304 + block SHA-256 cache)
sklint update

# Swap decision-model provider on the fly
sklint lint --provider gemini ~/.agents/skills/monid/SKILL.md
sklint lint --provider groq   ~/.agents/skills/monid/SKILL.md
```
