package render

import (
	"fmt"
	"html"
	"os"
	"path/filepath"
	"strings"

	"github.com/novarii/sklint/internal/circuit"
)

// tabPills lists, in display order, the per-action count pills on a tab and
// the CSS class each one uses.
var tabPills = []struct {
	action string // key in Report.Counts
	class  string // pill-<class>
}{
	{action: "BLOCK", class: "strip"},
	{action: "REWRITE", class: "rewrite"},
	{action: "STRIP", class: "strip"},
	{action: "REVIEW", class: "warn"},
}

func WriteHTML(reports []Report, outPath string) error {
	var tabs, panels strings.Builder

	for idx, rep := range reports {
		c := rep.Counts
		active := ""
		if idx == 0 {
			active = "active"
		}
		changed := c["BLOCK"] + c["REWRITE"] + c["STRIP"] + c["REVIEW"]

		fmt.Fprintf(&tabs, `<button class="tab %s" data-tab="%d"><span class="tab-name">%s</span><span class="tab-pills">`,
			active, idx, html.EscapeString(Safe(rep.Label)))
		if rep.Error != "" || rep.InstallError != "" {
			tabs.WriteString(`<span class="pill pill-strip">error</span>`)
		}
		if rep.Error == "" {
			for _, p := range tabPills {
				if n := c[p.action]; n > 0 {
					fmt.Fprintf(&tabs, `<span class="pill pill-%s">%d %s</span>`, p.class, n, strings.ToLower(p.action))
				}
			}
			if changed == 0 && rep.InstallError == "" {
				tabs.WriteString(`<span class="pill pill-ok">clean</span>`)
			}
		}
		tabs.WriteString(`</span></button>`)

		if rep.Error != "" {
			fmt.Fprintf(&panels,
				`<section class="panel %s" data-panel="%d"><div class="meta-bar"><div class="meta-stats"><span><strong>ERROR:</strong> %s</span></div></div></section>`,
				active, idx, html.EscapeString(Safe(rep.Error)),
			)
			continue
		}

		var rows strings.Builder
		if rep.InstallError != "" {
			fmt.Fprintf(&rows, `<div class="meta-bar"><div class="meta-stats"><span><strong>NOT INSTALLED:</strong> %s</span></div></div>`, html.EscapeString(Safe(rep.InstallError)))
		}
		for _, it := range rep.Items {
			b := it.Block
			act := it.Decision.Action
			isChanged := act != circuit.ActionKeep
			dataCh := "0"
			if isChanged {
				dataCh = "1"
			}
			escText := html.EscapeString(Safe(b.Text))

			var trace strings.Builder
			if isChanged {
				var jRows strings.Builder
				for _, p := range topScores(it.Scores, 0.05) {
					pct := int(p.v*100 + 0.5)
					barCls := "bar-lo"
					if p.k == "is_essential_usage_doc" {
						barCls = "bar-ess"
					} else if p.v >= 0.65 {
						barCls = "bar-hi"
					} else if p.v >= 0.40 {
						barCls = "bar-mid"
					}
					fmt.Fprintf(&jRows, `<div class="t-row"><span class="t-key">%s</span><span class="t-bar"><span class="%s" style="width:%d%%"></span></span><span class="t-val">%.2f</span></div>`,
						html.EscapeString(p.k), barCls, pct, p.v)
				}
				var fTags strings.Builder
				for _, f := range it.Facts.TrueList() {
					fmt.Fprintf(&fTags, `<span class="fact-tag">%s</span>`, html.EscapeString(f))
				}
				openAttr := ""
				if act == circuit.ActionStrip || act == circuit.ActionBlock || act == circuit.ActionRewrite || act == circuit.ActionReview {
					openAttr = "open"
				}
				jHTML := jRows.String()
				if jHTML == "" {
					jHTML = `<div class="muted">decided by code alone (no model scores)</div>`
				}
				fHTML := fTags.String()
				if fHTML == "" {
					fHTML = `<span class="muted">none true</span>`
				}
				noteHTML := ""
				if it.Decision.Note != "" {
					noteHTML = fmt.Sprintf(`<div class="trace-note">%s</div>`, html.EscapeString(it.Decision.Note))
				}
				fmt.Fprintf(&trace,
					`<details class="trace" %s><summary><span class="badge badge-%s">%s</span><span class="rule-name">%s</span><span class="loc">L%d–%d%s · %s</span></summary>%s<div class="trace-body"><div class="trace-col"><div class="trace-hdr">judgments · %s (%s)</div>%s</div><div class="trace-col"><div class="trace-hdr">facts · code</div><div class="facts-wrap">%s</div></div></div></details>`,
					openAttr, strings.ToLower(string(act)), act, html.EscapeString(it.Decision.Rule),
					b.StartLine, b.EndLine, passLabel(it.Pass), html.EscapeString(Safe(b.Heading)),
					noteHTML, html.EscapeString(rep.Provider), html.EscapeString(Safe(rep.Model)), jHTML, fHTML,
				)
			}

			var leftCell, rightCell string
			switch act {
			case circuit.ActionStrip, circuit.ActionBlock:
				// A BLOCK removes nothing: the whole write is refused.
				note := "Removed by <code>%s</code>"
				if act == circuit.ActionBlock {
					note = "Blocked by <code>%s</code>, nothing written"
				}
				leftCell = fmt.Sprintf(`<div class="cell cell-before"><div class="line-no">L%d–%d</div><pre class="code del">%s</pre></div>`, b.StartLine, b.EndLine, escText)
				rightCell = fmt.Sprintf(`<div class="cell cell-after cell-removed"><div class="removed-note">`+note+`</div></div>`, html.EscapeString(it.Decision.Rule))
			case circuit.ActionRewrite:
				leftCell = fmt.Sprintf(`<div class="cell cell-before"><div class="line-no">L%d–%d (raw upstream)</div><pre class="code del">%s</pre></div>`, b.StartLine, b.EndLine, escText)
				rightCell = fmt.Sprintf(`<div class="cell cell-after"><div class="line-no">Rewritten safely via <code>%s</code></div><pre class="code ins">%s</pre></div>`, html.EscapeString(it.Decision.Rule), html.EscapeString(Safe(it.Decision.Replacement)))
			case circuit.ActionReview:
				leftCell = fmt.Sprintf(`<div class="cell cell-before"><div class="line-no">L%d–%d</div><pre class="code">%s</pre></div>`, b.StartLine, b.EndLine, escText)
				rightCell = fmt.Sprintf(`<div class="cell cell-after"><div class="line-no">Kept — surface to agent/human to trim clause</div><pre class="code">%s</pre></div>`, escText)
			default:
				leftCell = fmt.Sprintf(`<div class="cell cell-before"><div class="line-no">L%d–%d</div><pre class="code">%s</pre></div>`, b.StartLine, b.EndLine, escText)
				rightCell = fmt.Sprintf(`<div class="cell cell-after"><div class="line-no">L%d–%d</div><pre class="code">%s</pre></div>`, b.StartLine, b.EndLine, escText)
			}

			fmt.Fprintf(&rows, `<div class="row row-%s" data-changed="%s"><div class="pair">%s%s</div>%s</div>`,
				strings.ToLower(string(act)), dataCh, leftCell, rightCell, trace.String())
		}

		fmt.Fprintf(&panels,
			`<section class="panel %s" data-panel="%d"><div class="meta-bar"><div class="meta-stats"><span><strong>%d → %d</strong> lines</span><span><strong>%d</strong> blocked</span><span><strong>%d</strong> rewritten</span><span><strong>%d</strong> stripped</span><span><strong>%d</strong> review</span><span><strong>%d</strong> untouched</span><span><strong>%dms</strong> (%s/%s · %d cached)</span></div><div class="meta-actions"><label class="toggle"><input type="checkbox" class="only-changed" checked> Show changed &amp; review only</label></div></div><div class="col-headers"><div>Before (Upstream SKILL.md)</div><div>After (Sanitized SKILL.md)</div></div><div class="diff-list">%s</div></section>`,
			active, idx, rep.BeforeLines, rep.AfterLines, c["BLOCK"], c["REWRITE"], c["STRIP"], c["REVIEW"], c["KEEP"],
			rep.ElapsedMs, html.EscapeString(rep.Provider), html.EscapeString(Safe(rep.Model)), rep.CacheHits,
			rows.String(),
		)
	}

	doc := strings.NewReplacer("{{TABS}}", tabs.String(), "{{PANELS}}", panels.String()).Replace(htmlShell)
	return writeReport(outPath, []byte(doc))
}

// passLabel marks a finding from a re-check of the sanitized text, whose
// line numbers refer to that pass.
func passLabel(pass int) string {
	if pass == 0 {
		return ""
	}
	return fmt.Sprintf(" [after pass %d]", pass)
}

// writeReport writes a report through a fresh temporary file and a rename,
// refusing an existing symlink: a report never writes through a link onto
// some other file.
func writeReport(outPath string, data []byte) error {
	if fi, err := os.Lstat(outPath); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symlink; refusing to write a report through it", outPath)
	} else if err == nil && !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file; refusing to replace it with a report", outPath)
	}
	dir := filepath.Dir(outPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(outPath)+".*.tmp")
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		os.Remove(f.Name())
		return werr
	}
	if err := os.Rename(f.Name(), outPath); err != nil {
		os.Remove(f.Name())
		return err
	}
	return nil
}

const htmlShell = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>sklint — Before vs. After</title>
<style>
  :root {
    --bg: #fafafa; --surface: #ffffff; --surface-2: #f4f4f5; --border: #e4e4e7;
    --text: #18181b; --muted: #71717a;
    --strip-bg: #fef2f2; --strip-border: #fecaca; --strip-fg: #b91c1c;
    --rew-bg: #eff6ff; --rew-border: #bfdbfe; --rew-fg: #1d4ed8;
    --warn-bg: #fffbeb; --warn-border: #fde68a; --warn-fg: #b45309;
    --ok-bg: #f0fdf4; --ok-fg: #15803d; --ess-fg: #0369a1;
    --mono: ui-monospace, "SF Mono", Menlo, Consolas, monospace;
    --sans: -apple-system, BlinkMacSystemFont, "Inter", "Segoe UI", sans-serif;
  }
  * { box-sizing: border-box; }
  body { margin: 0; background: var(--bg); color: var(--text); font-family: var(--sans); font-size: 14px; line-height: 1.5; -webkit-font-smoothing: antialiased; }
  header { background: var(--surface); border-bottom: 1px solid var(--border); padding: 20px 28px 0; position: sticky; top: 0; z-index: 20; }
  .hdr-top { display: flex; justify-content: space-between; align-items: baseline; gap: 16px; flex-wrap: wrap; margin-bottom: 14px; }
  h1 { margin: 0; font-size: 17px; font-weight: 600; letter-spacing: -0.015em; }
  .sub { color: var(--muted); font-size: 13px; }
  .tabs { display: flex; gap: 4px; overflow-x: auto; }
  .tab { appearance: none; background: transparent; border: 0; border-bottom: 2px solid transparent; padding: 10px 14px; cursor: pointer; display: inline-flex; align-items: center; gap: 8px; font: inherit; color: var(--muted); transition: color 120ms ease, border-color 120ms ease; }
  .tab:hover { color: var(--text); }
  .tab.active { color: var(--text); font-weight: 600; border-bottom-color: var(--text); }
  .tab-pills { display: inline-flex; gap: 5px; }
  .pill { font-size: 11px; font-weight: 500; padding: 1px 7px; border-radius: 999px; font-variant-numeric: tabular-nums; }
  .pill-strip { background: var(--strip-bg); color: var(--strip-fg); border: 1px solid var(--strip-border); }
  .pill-rewrite { background: var(--rew-bg); color: var(--rew-fg); border: 1px solid var(--rew-border); }
  .pill-warn { background: var(--warn-bg); color: var(--warn-fg); border: 1px solid var(--warn-border); }
  .pill-ok { background: var(--ok-bg); color: var(--ok-fg); }
  main { max-width: 1440px; margin: 0 auto; padding: 20px 28px 64px; }
  .panel { display: none; }
  .panel.active { display: block; }
  .meta-bar { display: flex; justify-content: space-between; align-items: center; flex-wrap: wrap; gap: 12px; margin-bottom: 14px; }
  .meta-stats { display: flex; gap: 18px; flex-wrap: wrap; color: var(--muted); font-size: 13px; font-variant-numeric: tabular-nums; }
  .meta-stats strong { color: var(--text); font-weight: 600; }
  .toggle { display: inline-flex; align-items: center; gap: 7px; font-size: 13px; color: var(--text); cursor: pointer; user-select: none; }
  .col-headers { display: grid; grid-template-columns: 1fr 1fr; gap: 1px; background: var(--border); border: 1px solid var(--border); border-bottom: 0; border-radius: 8px 8px 0 0; overflow: hidden; }
  .col-headers > div { background: var(--surface-2); padding: 9px 14px; font-size: 12px; font-weight: 600; color: var(--muted); text-transform: uppercase; letter-spacing: 0.04em; }
  .diff-list { border: 1px solid var(--border); border-radius: 0 0 8px 8px; background: var(--surface); overflow: hidden; }
  .row { border-bottom: 1px solid var(--border); }
  .row:last-child { border-bottom: 0; }
  .diff-list.filtered .row[data-changed="0"] { display: none; }
  .pair { display: grid; grid-template-columns: 1fr 1fr; gap: 1px; background: var(--border); }
  .cell { background: var(--surface); padding: 10px 14px; min-width: 0; }
  .row-strip .cell-before, .row-block .cell-before { background: var(--strip-bg); }
  .row-strip .cell-after, .row-block .cell-after { background: #fcfcfd; display: flex; align-items: center; }
  .row-rewrite .cell-before { background: var(--strip-bg); }
  .row-rewrite .cell-after { background: var(--rew-bg); }
  .row-review .cell-before, .row-review .cell-after { background: var(--warn-bg); }
  .line-no { font-family: var(--mono); font-size: 11px; color: var(--muted); margin-bottom: 4px; font-variant-numeric: tabular-nums; }
  pre.code { margin: 0; font-family: var(--mono); font-size: 12.5px; line-height: 1.55; white-space: pre-wrap; word-break: break-word; color: var(--text); }
  pre.code.del { color: #7f1d1d; text-decoration: line-through; text-decoration-color: rgba(185, 28, 28, 0.35); }
  pre.code.ins { color: #1e3a8a; }
  .removed-note { font-size: 12px; color: var(--muted); font-style: italic; }
  .removed-note code { font-family: var(--mono); font-style: normal; color: var(--strip-fg); background: var(--strip-bg); padding: 1px 5px; border-radius: 4px; }
  details.trace { background: var(--surface-2); border-top: 1px solid var(--border); padding: 7px 14px; }
  details.trace summary { list-style: none; cursor: pointer; display: flex; align-items: center; gap: 8px; font-size: 12px; }
  details.trace summary::-webkit-details-marker { display: none; }
  .badge { font-family: var(--mono); font-size: 10.5px; font-weight: 700; padding: 1px 6px; border-radius: 4px; letter-spacing: 0.03em; }
  .badge-strip, .badge-block { background: var(--strip-fg); color: #fff; }
  .badge-rewrite { background: var(--rew-fg); color: #fff; }
  .badge-review { background: var(--warn-fg); color: #fff; }
  .rule-name { font-family: var(--mono); font-weight: 600; color: var(--text); }
  .loc { color: var(--muted); margin-left: auto; font-family: var(--mono); font-size: 11px; }
  .trace-note { font-size: 12px; color: var(--text); padding: 6px 0 2px; }
  .trace-body { display: grid; grid-template-columns: 1.4fr 1fr; gap: 20px; padding: 8px 0 4px; }
  .trace-hdr { font-family: var(--mono); font-size: 11px; color: var(--muted); margin-bottom: 6px; }
  .t-row { display: grid; grid-template-columns: 215px 1fr 40px; align-items: center; gap: 10px; font-family: var(--mono); font-size: 11.5px; margin-bottom: 4px; }
  .t-key { color: var(--text); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .t-bar { height: 6px; background: #e4e4e7; border-radius: 99px; overflow: hidden; }
  .t-bar > span { display: block; height: 100%; border-radius: 99px; }
  .bar-hi { background: var(--strip-fg); }
  .bar-mid { background: var(--warn-fg); }
  .bar-lo { background: #a1a1aa; }
  .bar-ess { background: var(--ess-fg); }
  .t-val { text-align: right; font-variant-numeric: tabular-nums; color: var(--muted); }
  .facts-wrap { display: flex; flex-wrap: wrap; gap: 6px; }
  .fact-tag { font-family: var(--mono); font-size: 11px; background: var(--surface); border: 1px solid var(--border); padding: 2px 7px; border-radius: 4px; color: var(--text); }
  .muted { color: var(--muted); font-size: 12px; }
  @media (max-width: 900px) { .pair, .col-headers, .trace-body { grid-template-columns: 1fr; } }
</style>
</head>
<body>
<header>
  <div class="hdr-top">
    <h1>sklint — SKILL.md Before vs. After</h1>
    <div class="sub">System-One atomic judgments + deterministic code circuit · zero LLM rewriting</div>
  </div>
  <div class="tabs">{{TABS}}</div>
</header>
<main>{{PANELS}}</main>
<script>
  const tabs = document.querySelectorAll('.tab');
  const panels = document.querySelectorAll('.panel');
  tabs.forEach(t => t.addEventListener('click', () => {
    tabs.forEach(x => x.classList.remove('active'));
    panels.forEach(x => x.classList.remove('active'));
    t.classList.add('active');
    document.querySelector('.panel[data-panel="' + t.dataset.tab + '"]').classList.add('active');
  }));
  document.querySelectorAll('.panel').forEach(p => {
    const list = p.querySelector('.diff-list');
    const cb = p.querySelector('.only-changed');
    if (!list || !cb) return;
    const sync = () => list.classList.toggle('filtered', cb.checked);
    cb.addEventListener('change', sync);
    sync();
  });
</script>
</body>
</html>
`
