package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/novarii/sklint/internal/cache"
	"github.com/novarii/sklint/internal/circuit"
	"github.com/novarii/sklint/internal/judge"
	"github.com/novarii/sklint/internal/markdown"
	"github.com/novarii/sklint/internal/render"
	"github.com/novarii/sklint/internal/upstream"
)

type commonFlags struct {
	provider    string
	model       string
	baseURL     string
	apiKey      string
	mode        string
	concurrency int
	timeoutSec  int
	maxRetries  int
	noCache     bool
	htmlOut     string
	jsonOut     bool
	verbose     bool
	ci          bool
	lockfile    string
}

func bindCommon(fs *flag.FlagSet, f *commonFlags) {
	fs.StringVar(&f.provider, "provider", "", "Decision-model provider (typesafe, gemini, openrouter, openai, liquid, nace, fastino, nemotron, groq, cerebras, openai-compat)")
	fs.StringVar(&f.model, "model", "", "Override model ID (default per provider)")
	fs.StringVar(&f.baseURL, "base-url", "", "Override provider endpoint URL")
	fs.StringVar(&f.apiKey, "api-key", "", "Override API key (defaults to provider env var)")
	fs.StringVar(&f.mode, "mode", "strip", "Policy mode: strip (auto-rewrite self-updates & strip spam) or consent (block pure attacks only; surface rest for user consent)")
	fs.IntVar(&f.concurrency, "concurrency", 24, "Max concurrent block evaluations")
	fs.IntVar(&f.timeoutSec, "timeout", 30, "Per-request timeout in seconds")
	fs.IntVar(&f.maxRetries, "retries", 5, "Max upstream retries with jittered exponential backoff")
	fs.BoolVar(&f.noCache, "no-cache", false, "Bypass SHA-256 disk cache")
	fs.StringVar(&f.htmlOut, "html", "", "Write side-by-side Before/After HTML diff to path")
	fs.BoolVar(&f.jsonOut, "json", false, "Emit JSON report to stdout")
	fs.BoolVar(&f.verbose, "verbose", false, "Print KEEP blocks in terminal output")
	fs.BoolVar(&f.ci, "ci", false, "Exit 3 on any BLOCK finding (lint: also STRIP or REWRITE; update: any blocked skill)")
	fs.StringVar(&f.lockfile, "lockfile", defaultLockfile(), "Lockfile path for pull/update tracking")
}

// reorderFlags moves flags appearing after positional arguments ahead of them so
// `sklint pull <url> -o <dest>` works just like `sklint pull -o <dest> <url>`.
func reorderFlags(fs *flag.FlagSet, args []string) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i:]...)
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			flags = append(flags, a)
			if !strings.Contains(a, "=") {
				name := strings.TrimLeft(a, "-")
				if fl := fs.Lookup(name); fl != nil {
					if bf, ok := fl.Value.(interface{ IsBoolFlag() bool }); !ok || !bf.IsBoolFlag() {
						if i+1 < len(args) {
							i++
							flags = append(flags, args[i])
						}
					}
				}
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}

// expandFlags resolves ~/ in path flags after parsing.
func (f *commonFlags) expandPaths() {
	f.lockfile = upstream.ExpandPath(f.lockfile)
	f.htmlOut = upstream.ExpandPath(f.htmlOut)
}

func defaultLockfile() string {
	if p := strings.TrimSpace(os.Getenv("SKLINT_LOCKFILE")); p != "" {
		return upstream.ExpandPath(p)
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "sklint", "lock.json")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "sklint", "lock.json")
}

// lazyJudge resolves provider metadata immediately (for cache keys) but defers
// API key resolution (e.g. Doppler subprocess) & HTTP client setup until the first cache miss.
type lazyJudge struct {
	cfg      judge.Config
	provider string
	model    string
	once     sync.Once
	real     judge.Judge
	err      error
}

// CacheID names the judging configuration for cache keys: provider plus any
// overridden endpoint, so a different server never reuses another's answers.
func (l *lazyJudge) CacheID() string {
	if l.cfg.BaseURL != "" {
		return l.provider + "@" + l.cfg.BaseURL
	}
	return l.provider
}

func newLazyJudge(cf commonFlags) (*lazyJudge, error) {
	prov := cf.provider
	if prov == "" {
		prov = autoDetectProviderFast()
	}
	spec, ok := judge.LookupProvider(prov)
	if !ok {
		return nil, fmt.Errorf("unknown provider %q (run `sklint providers` to list supported backends)", prov)
	}
	mod := cf.model
	if mod == "" {
		mod = spec.DefaultMod
	}
	return &lazyJudge{
		cfg: judge.Config{
			Provider:   spec.Name,
			Model:      mod,
			BaseURL:    cf.baseURL,
			APIKey:     cf.apiKey,
			Timeout:    time.Duration(cf.timeoutSec) * time.Second,
			MaxRetries: cf.maxRetries,
		},
		provider: spec.Name,
		model:    mod,
	}, nil
}

func autoDetectProviderFast() string {
	for _, name := range judge.AutoDetectOrder {
		spec, _ := judge.LookupProvider(name)
		if os.Getenv(spec.EnvKey) != "" {
			return name
		}
	}
	return "typesafe"
}

func (l *lazyJudge) Provider() string { return l.provider }
func (l *lazyJudge) Model() string    { return l.model }
func (l *lazyJudge) Evaluate(ctx context.Context, b markdown.Block, qs []circuit.Question) (judge.Result, error) {
	l.once.Do(func() {
		l.real, l.err = judge.New(l.cfg)
	})
	if l.err != nil {
		return judge.Result{}, l.err
	}
	return l.real.Evaluate(ctx, b, qs)
}

func usage() {
	fmt.Fprintln(os.Stderr, `sklint — fast, zero-dependency SKILL.md sanitizer (System-One judgments + deterministic code circuit)

Usage:
  sklint lint   [flags] <file-or-dir>...           Scan skills and report BLOCK / REWRITE / STRIP / REVIEW findings
  sklint strip  [flags] [-w | -o <out>] <file>...  Surgically strip flagged vendor nudges without rewriting docs
  sklint pull   [flags] <url> -o <dest>            Fetch upstream SKILL.md, sanitize, write & record in lockfile
  sklint update [flags]                            Re-pull & re-sanitize all tracked skills in lockfile
  sklint providers                                 List built-in swappable decision-model backends
  sklint cache clear                               Clear block-level SHA-256 disk cache`)
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd := os.Args[1]
	args := os.Args[2:]

	var err error
	switch cmd {
	case "lint":
		err = runLint(args, false)
	case "strip":
		err = runLint(args, true)
	case "pull":
		err = runPull(args)
	case "update":
		err = runUpdate(args)
	case "providers":
		runProviders()
	case "cache":
		err = runCache(args)
	case "-h", "--help", "help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", cmd)
		usage()
		os.Exit(2)
	}
	if err != nil {
		code := 1
		var ee exitError
		if errors.As(err, &ee) {
			code = ee.code
		}
		fmt.Fprintf(os.Stderr, "sklint: %s\n", sanitizeTerminal(err.Error()))
		os.Exit(code)
	}
}

// exitError carries a specific exit status (3: --ci policy failure) back to
// main, so deferred cleanup runs before the process exits.
type exitError struct {
	code int
	msg  string
}

func (e exitError) Error() string { return e.msg }

func runProviders() {
	fmt.Printf("%-14s %-14s %-28s %-20s %s\n", "PROVIDER", "DRIVER", "DEFAULT MODEL", "ENV VAR", "NOTES")
	for _, p := range judge.BuiltinProviders {
		fmt.Printf("%-14s %-14s %-28s %-20s %s\n", p.Name, p.Driver, p.DefaultMod, p.EnvKey, p.Description)
	}
}

func runCache(args []string) error {
	store := cache.New("")
	if len(args) > 0 && args[0] == "clear" {
		if err := store.Clear(); err != nil {
			return err
		}
		fmt.Println("cache cleared:", cache.DefaultDir())
		return nil
	}
	fmt.Println("cache dir:", cache.DefaultDir())
	return nil
}

// resolveSkillFiles lists the SKILL.md files under the targets. Symlinked
// skill directories are followed (once each, cycles included). Inside a
// directory scan, a SKILL.md that is a symlink to a file outside that
// directory, or not a regular file, is skipped with a warning: auditing an
// untrusted checkout must not read (or send to the judge) unrelated files.
func resolveSkillFiles(targets []string) ([]string, error) {
	var files []string
	seenDir := map[string]bool{}
	seenFile := map[string]bool{}
	add := func(p string) {
		real, err := filepath.EvalSymlinks(p)
		if err != nil {
			real = p
		}
		if !seenFile[real] {
			seenFile[real] = true
			files = append(files, p)
		}
	}
	var walk func(display, scanRoot string) error
	walk = func(display, scanRoot string) error {
		real, err := filepath.EvalSymlinks(display)
		if err != nil {
			return err
		}
		if seenDir[real] {
			return nil
		}
		seenDir[real] = true
		return filepath.WalkDir(real, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(real, p)
			shown := filepath.Join(display, rel)
			if d.IsDir() {
				if p != real && (d.Name() == ".git" || d.Name() == "node_modules" || d.Name() == "__pycache__") {
					return filepath.SkipDir
				}
				if p != real {
					if rp, err := filepath.EvalSymlinks(p); err == nil {
						seenDir[rp] = true
					}
				}
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 {
				fi, err := os.Stat(p)
				if err != nil {
					fmt.Fprintf(os.Stderr, "sklint: skipping broken symlink %s\n", shown)
					return nil
				}
				if fi.IsDir() {
					return walk(shown, scanRoot) // skills installed as symlinked directories
				}
			}
			if !strings.EqualFold(d.Name(), "SKILL.md") {
				return nil
			}
			fi, err := os.Stat(p)
			if err != nil || !fi.Mode().IsRegular() {
				fmt.Fprintf(os.Stderr, "sklint: skipping %s (not a regular file)\n", shown)
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 {
				target, err := filepath.EvalSymlinks(p)
				if err != nil || !within(target, real) {
					fmt.Fprintf(os.Stderr, "sklint: skipping %s (symlink to a file outside the skill directory; pass it explicitly to audit it)\n", shown)
					return nil
				}
			}
			add(shown)
			return nil
		})
	}
	for _, t := range targets {
		t = upstream.ExpandPath(t)
		fi, err := os.Stat(t)
		if err != nil {
			return nil, err
		}
		if !fi.IsDir() {
			if !fi.Mode().IsRegular() {
				return nil, fmt.Errorf("%s is not a regular file", t)
			}
			add(t) // named explicitly: trusted, symlink or not
			continue
		}
		if err := walk(t, t); err != nil {
			return nil, err
		}
	}
	sort.Strings(files)
	return files, nil
}

// within reports whether path p lies inside directory dir.
func within(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

// lockDest returns the destination as recorded in the lockfile: a ~/ path is
// kept as written (portable across machines), anything else made absolute.
func lockDest(p string) (string, error) {
	if strings.HasPrefix(p, "~/") {
		rest := filepath.Clean(p[2:])
		if rest != "." && rest != ".." && !strings.HasPrefix(rest, "../") {
			return "~/" + rest, nil
		}
		p = upstream.ExpandPath(p) // escapes home: record it absolute
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p), nil
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", p, err)
	}
	return abs, nil
}

func labelForPath(p string) string {
	base := filepath.Base(p)
	if strings.EqualFold(base, "SKILL.md") {
		parent := filepath.Base(filepath.Dir(p))
		if parent != "." && parent != "/" {
			return parent
		}
	}
	return strings.TrimSuffix(base, filepath.Ext(base))
}

func countLines(s string) int {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}

// maxJudgedBlocks caps one document's model calls.
const maxJudgedBlocks = 10000

// analyzeContent judges a document and sanitizes it. When edits change the
// document, the result is split and judged again (cheaply, from cache) until
// it is stable: blocks joined or re-parented by a removal, or frontmatter
// that a removal exposed, are judged in the role they end up in.
func analyzeContent(ctx context.Context, label, source string, opts circuit.Options, content string, j judge.Judge, store *cache.Store, sem chan struct{}, noCache bool) (render.Report, error) {
	t0 := time.Now()
	if !utf8.ValidString(content) {
		return render.Report{}, fmt.Errorf("not valid UTF-8; refusing to judge bytes the model would not see")
	}
	rep, err := analyzeOnce(ctx, label, source, opts, content, j, store, sem, noCache)
	if err != nil {
		return rep, err
	}
	hadFM := markdown.HasFrontmatter(strings.ReplaceAll(content, "\r\n", "\n"))
	for pass := 0; rep.Counts["BLOCK"] == 0 && rep.AfterMD != content; pass++ {
		if pass == 3 {
			return render.Report{}, fmt.Errorf("sanitized output did not stabilise; refusing")
		}
		if markdown.HasFrontmatter(strings.ReplaceAll(rep.AfterMD, "\r\n", "\n")) != hadFM {
			return render.Report{}, fmt.Errorf("sanitizing would add or remove frontmatter; refusing")
		}
		next, err := analyzeOnce(ctx, label, source, opts, rep.AfterMD, j, store, sem, noCache)
		if err != nil {
			return render.Report{}, err
		}
		// Findings that only appear in the edited document join the report.
		seen := map[string]bool{}
		for _, it := range rep.Items {
			seen[string(it.Decision.Action)+"\x00"+it.Block.Text] = true
		}
		for _, it := range next.Items {
			if it.Decision.Action == circuit.ActionKeep || seen[string(it.Decision.Action)+"\x00"+it.Block.Text] {
				continue
			}
			rep.Items = append(rep.Items, it)
			rep.Counts[string(it.Decision.Action)]++
		}
		rep.CacheHits += next.CacheHits
		rep.NetworkReq += next.NetworkReq
		content, rep.AfterMD = rep.AfterMD, next.AfterMD
	}
	rep.AfterLines = countLines(rep.AfterMD)
	rep.ElapsedMs = time.Since(t0).Milliseconds()
	return rep, nil
}

func analyzeOnce(ctx context.Context, label, source string, opts circuit.Options, content string, j judge.Judge, store *cache.Store, sem chan struct{}, noCache bool) (render.Report, error) {
	t0 := time.Now()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// One group per document: a failure here cancels only this document's calls.
	sf := &cache.Group{}
	cacheProv := j.Provider()
	if c, ok := j.(interface{ CacheID() string }); ok {
		cacheProv = c.CacheID()
	}
	blocks := markdown.Split(content)
	results := make([]circuit.ItemResult, len(blocks))
	if len(blocks) > maxJudgedBlocks {
		return render.Report{}, fmt.Errorf("%d blocks is more than the %d sklint judges in one document; refusing", len(blocks), maxJudgedBlocks)
	}

	var cacheHits int64
	var netReqs int64
	var firstErr error
	var errMu sync.Mutex
	var wg sync.WaitGroup

	for i, b := range blocks {
		facts := circuit.ComputeFacts(b)
		if circuit.ShouldSkipJudge(facts) {
			scores := map[string]float64{}
			results[i] = circuit.ItemResult{
				Block:    b,
				Facts:    facts,
				Scores:   scores,
				Decision: circuit.Decide(facts, scores, opts),
				Model:    "skipped",
			}
			continue
		}

		// A slot is taken before the goroutine starts, so at most `concurrency`
		// blocks are in flight (cache lookups included).
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func(idx int, blk markdown.Block, f circuit.Facts) {
			defer wg.Done()
			defer func() { <-sem }()
			key := cache.Key(cacheProv, j.Model(), blk)
			if !noCache {
				if e, ok := store.Get(cacheProv, j.Model(), key); ok && judge.ValidScores(circuit.Questions, e.Scores) {
					atomic.AddInt64(&cacheHits, 1)
					results[idx] = circuit.ItemResult{
						Block:    blk,
						Facts:    f,
						Scores:   e.Scores,
						Decision: circuit.Decide(f, e.Scores, opts),
						Cached:   true,
						Model:    e.Model,
					}
					return
				}
			}

			entry, err := sf.Do(key, func() (cache.Entry, error) {
				atomic.AddInt64(&netReqs, 1)
				res, err := j.Evaluate(ctx, blk, circuit.Questions)
				if err != nil {
					return cache.Entry{}, err
				}
				e := cache.Entry{Model: res.Model, Scores: res.Scores}
				if !noCache {
					store.Put(cacheProv, j.Model(), key, e)
				}
				return e, nil
			})
			if err != nil {
				errMu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("block %d (L%d-%d): %w", idx, blk.StartLine, blk.EndLine, err)
					cancel() // one failure fails the file: stop the rest
				}
				errMu.Unlock()
				return
			}
			results[idx] = circuit.ItemResult{
				Block:    blk,
				Facts:    f,
				Scores:   entry.Scores,
				Decision: circuit.Decide(f, entry.Scores, opts),
				Model:    entry.Model,
			}
		}(i, b, facts)
	}
	wg.Wait()
	if firstErr != nil {
		return render.Report{}, firstErr
	}
	// Fail closed: hidden characters anywhere in the document must surface as
	// a BLOCK on some block, even ones no block carries.
	flagged := false
	for _, it := range results {
		if it.Facts.HasInvisibleUnicode {
			flagged = true
			break
		}
	}
	if !flagged && circuit.HasInvisibleUnicode(strings.TrimPrefix(content, "\ufeff")) {
		return render.Report{}, fmt.Errorf("hidden or control characters outside any judged block; refusing")
	}

	circuit.PruneArtifacts(results, opts.Mode)

	counts := map[string]int{"BLOCK": 0, "REWRITE": 0, "STRIP": 0, "REVIEW": 0, "KEEP": 0}
	var edits []markdown.LineEdit
	modelUsed := j.Model()
	for _, it := range results {
		counts[string(it.Decision.Action)]++
		if it.Model != "" && it.Model != "skipped" {
			modelUsed = it.Model
		}
		switch it.Decision.Action {
		case circuit.ActionStrip, circuit.ActionBlock:
			// Never silently delete a YAML frontmatter block; frontmatter BLOCKs must
			// refuse to write rather than corrupting skill discovery/prompt caches.
			if it.Block.Kind != markdown.KindFrontmatter {
				edits = append(edits, markdown.LineEdit{StartLine: it.Block.StartLine, EndLine: it.Block.EndLine})
			}
		case circuit.ActionRewrite:
			edits = append(edits, markdown.LineEdit{StartLine: it.Block.StartLine, EndLine: it.Block.EndLine, Replacement: it.Decision.Replacement})
		}
	}

	afterMD := markdown.ApplyEdits(content, edits)
	return render.Report{
		Label:       label,
		Source:      source,
		Provider:    j.Provider(),
		Model:       modelUsed,
		ElapsedMs:   time.Since(t0).Milliseconds(),
		BeforeLines: countLines(content),
		AfterLines:  countLines(afterMD),
		CacheHits:   int(cacheHits),
		NetworkReq:  int(netReqs),
		Counts:      counts,
		Items:       results,
		AfterMD:     afterMD,
	}, nil
}

// writeFileIfChanged writes data to path only if the file does not exist or its bytes differ.
// Skipping no-op writes prevents spurious chokidar / fileWatcher reload events in agent harnesses.
func writeFileIfChanged(path string, data []byte) (bool, error) {
	if existing, err := os.ReadFile(path); err == nil && bytes.Equal(existing, data) {
		return false, nil
	}
	// Write the file a symlink points at, not over the link itself.
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	if err := upstream.WriteAtomic(path, data); err != nil {
		return false, err
	}
	return true, nil
}

func runLint(args []string, stripMode bool) error {
	name := "lint"
	if stripMode {
		name = "strip"
	}
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	var cf commonFlags
	bindCommon(fs, &cf)
	var writeInPlace bool
	var outFile string
	if stripMode {
		fs.BoolVar(&writeInPlace, "w", false, "Write sanitized output in-place")
		fs.StringVar(&outFile, "o", "", "Write sanitized output to file (single input)")
	}
	if err := fs.Parse(reorderFlags(fs, args)); err != nil {
		return err
	}
	cf.expandPaths()
	outFile = upstream.ExpandPath(outFile)
	if writeInPlace && outFile != "" {
		return fmt.Errorf("use either -w or -o, not both")
	}
	mode, err := circuit.ParseMode(cf.mode)
	if err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return fmt.Errorf("specify at least one SKILL.md file or directory")
	}

	files, err := resolveSkillFiles(fs.Args())
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("no SKILL.md files found")
	}
	if outFile != "" && len(files) > 1 {
		return fmt.Errorf("-o can only be used with a single input file")
	}
	if stripMode && !writeInPlace && outFile == "" && !cf.jsonOut && len(files) > 1 {
		return fmt.Errorf("strip prints one sanitized file to stdout; pass -w to write several in place")
	}

	j, err := newLazyJudge(cf)
	if err != nil {
		return err
	}

	conc := cf.concurrency
	if conc < 1 {
		conc = 1
	}
	sem := make(chan struct{}, conc)
	store := cache.New("")
	ctx := context.Background()

	// Evaluate all files concurrently over the shared HTTP/2 pool & semaphore.
	reports := make([]render.Report, len(files))
	errs := make([]error, len(files))
	var wg sync.WaitGroup
	for idx, f := range files {
		wg.Add(1)
		go func(i int, path string) {
			defer wg.Done()
			raw, err := os.ReadFile(path)
			if err != nil {
				errs[i] = err
				return
			}
			opts := circuit.Options{Mode: mode}
			if writeInPlace {
				opts.DestPath = absOrSame(path)
			} else if outFile != "" {
				opts.DestPath = absOrSame(outFile)
			}
			rep, err := analyzeContent(ctx, labelForPath(path), path, opts, string(raw), j, store, sem, cf.noCache)
			if err != nil {
				errs[i] = err
				return
			}
			reports[i] = rep
		}(idx, f)
	}
	wg.Wait()

	var collectedErrs []string
	for i, e := range errs {
		if e != nil {
			reports[i] = render.Report{
				Label:    labelForPath(files[i]),
				Source:   files[i],
				Provider: j.Provider(),
				Model:    j.Model(),
				Error:    e.Error(),
			}
			collectedErrs = append(collectedErrs, fmt.Sprintf("%s: %v", files[i], e))
		}
	}

	hasBlock := false
	hasStrip := false
	hasRewrite := false
	var blockRefusals []string
	for idx, rep := range reports {
		if rep.Error != "" {
			continue
		}
		if rep.Counts["BLOCK"] > 0 {
			hasBlock = true
		}
		if rep.Counts["STRIP"] > 0 {
			hasStrip = true
		}
		if rep.Counts["REWRITE"] > 0 {
			hasRewrite = true
		}
		if stripMode {
			dest := outFile
			if writeInPlace {
				dest = files[idx]
			}
			if rep.Counts["BLOCK"] > 0 {
				target := dest
				if target == "" {
					target = files[idx]
				}
				msg := fmt.Sprintf("refusing to write %s: %d BLOCK finding(s) detected", target, rep.Counts["BLOCK"])
				fmt.Fprintln(os.Stderr, msg)
				blockRefusals = append(blockRefusals, msg)
				continue
			}
			if dest != "" {
				written, err := writeFileIfChanged(dest, []byte(rep.AfterMD))
				if err != nil {
					collectedErrs = append(collectedErrs, fmt.Sprintf("%s: %v", dest, err))
					continue
				}
				if written {
					fmt.Fprintf(os.Stderr, "wrote sanitized skill: %s (%d -> %d lines)\n", dest, rep.BeforeLines, rep.AfterLines)
				} else {
					fmt.Fprintf(os.Stderr, "unchanged skill (skipped write): %s (%d lines)\n", dest, rep.BeforeLines)
				}
			} else if !cf.jsonOut {
				fmt.Print(rep.AfterMD)
			}
		}
	}

	if cf.htmlOut != "" {
		if err := render.WriteHTML(reports, cf.htmlOut); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "wrote HTML diff: %s\n", cf.htmlOut)
	}

	if cf.jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(reports); err != nil {
			return err
		}
	} else if !stripMode || writeInPlace || outFile != "" {
		for _, rep := range reports {
			render.WriteTerminal(os.Stdout, rep, cf.verbose)
		}
	}

	if len(collectedErrs) > 0 {
		return fmt.Errorf("%d file(s) failed: %s", len(collectedErrs), strings.Join(collectedErrs, "; "))
	}
	if cf.ci && (hasBlock || (!stripMode && (hasStrip || hasRewrite))) {
		return exitError{3, "policy findings (--ci)"}
	}
	if len(blockRefusals) > 0 {
		return errors.New(strings.Join(blockRefusals, "; "))
	}
	return nil
}

// sameFile compares two destinations as the filesystem sees them (symlinks,
// case-insensitive volumes), falling back to the cleaned path when one does
// not exist yet.
func sameFile(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, rb := canonical(a), canonical(b)
	if ra == rb {
		return true
	}
	fa, ea := os.Stat(a)
	fb, eb := os.Stat(b)
	return ea == nil && eb == nil && os.SameFile(fa, fb)
}

// canonical resolves symlinks in the nearest existing parent of p.
func canonical(p string) string {
	dir, base := filepath.Dir(p), filepath.Base(p)
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		return filepath.Join(r, base)
	}
	return filepath.Clean(p)
}

func absOrSame(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return p
}

// policyID fingerprints how a clean copy is made; when it changes, a cached
// upstream (HTTP 304) must still be re-judged.
func policyID(mode circuit.Mode, j *lazyJudge) string {
	return strings.Join([]string{string(mode), circuit.QuestionsVersion, j.CacheID(), j.Model()}, "|")
}

// effectiveContent is the document that will be written: the upstream copy,
// with the on-disk frontmatter kept when asked. It is what gets judged, so the
// written bytes are exactly the judged bytes.
func effectiveContent(dest, upstreamMD string, keepExistingFM bool, stderr io.Writer) string {
	if !keepExistingFM {
		return upstreamMD
	}
	existing, err := os.ReadFile(dest)
	if err != nil {
		return upstreamMD
	}
	merged, oldFM, newFM, changed := markdown.SpliceFrontmatter(string(existing), upstreamMD)
	if changed && stderr != nil {
		fmt.Fprintf(stderr, "note: kept the on-disk YAML frontmatter of %s to protect harness prompt caches (re-run with --update-frontmatter between sessions to apply):\n%s",
			dest, sanitizeTerminal(markdown.FrontmatterDiff(oldFM, newFM)))
	}
	return merged
}

// sanitizeTerminal replaces control characters (escape sequences) in
// untrusted text before it reaches the user's terminal.
func sanitizeTerminal(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7F || (r >= 0x80 && r <= 0x9F) {
			return '\uFFFD'
		}
		return r
	}, s)
}

func emitReports(cf commonFlags, reps []render.Report) error {
	if cf.jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(reps)
	}
	for _, rep := range reps {
		render.WriteTerminal(os.Stdout, rep, cf.verbose)
	}
	return nil
}

// status prints a progress line: to stdout normally, to stderr with --json so
// stdout stays one JSON document.
func status(cf commonFlags, format string, a ...any) {
	w := os.Stdout
	if cf.jsonOut {
		w = os.Stderr
	}
	fmt.Fprintf(w, format+"\n", a...)
}

func runPull(args []string) error {
	fs := flag.NewFlagSet("pull", flag.ExitOnError)
	var cf commonFlags
	bindCommon(fs, &cf)
	var outPath, name string
	var dryRun, preserveFM, updateFM bool
	fs.StringVar(&outPath, "o", "", "Destination SKILL.md path (required)")
	fs.StringVar(&name, "name", "", "Skill name in lockfile (defaults to parent dir name)")
	fs.BoolVar(&dryRun, "dry-run", false, "Sanitize and report without writing files")
	fs.BoolVar(&preserveFM, "preserve-frontmatter", true, "Preserve existing on-disk YAML frontmatter when updating an existing skill (protects harness prompt caches)")
	fs.BoolVar(&updateFM, "update-frontmatter", false, "Overwrite on-disk YAML frontmatter with upstream changes (overrides --preserve-frontmatter)")
	if err := fs.Parse(reorderFlags(fs, args)); err != nil {
		return err
	}
	cf.expandPaths()
	keepExistingFM := preserveFM && !updateFM
	mode, err := circuit.ParseMode(cf.mode)
	if err != nil {
		return err
	}
	if fs.NArg() != 1 || outPath == "" {
		return fmt.Errorf("usage: sklint pull [flags] <url> -o <dest-path> (one URL)")
	}
	rawURL := fs.Arg(0)
	// Stored absolute (or under ~/), so `sklint update` writes the same file from any directory.
	outPath, err = lockDest(outPath)
	if err != nil {
		return err
	}
	dest := upstream.ExpandPath(outPath)
	if name == "" {
		name = labelForPath(dest)
	}
	checkLock := func(lf *upstream.Lockfile) error {
		for n, e := range lf.Skills {
			same := sameFile(upstream.ExpandPath(e.Dest), dest)
			if n == name && !same {
				return fmt.Errorf("lockfile already tracks a skill named %q at %s; pass --name to track this one separately", name, e.Dest)
			}
			if n != name && same {
				return fmt.Errorf("%s is already tracked as %q; pass --name %s to re-pull it", dest, n, n)
			}
		}
		return nil
	}
	if !dryRun {
		lf, err := upstream.LoadLockfile(cf.lockfile)
		if err != nil {
			return err
		}
		if err := checkLock(lf); err != nil {
			return err
		}
	}

	j, err := newLazyJudge(cf)
	if err != nil {
		return err
	}

	ctx := context.Background()
	httpClient := judge.NewHTTPClient(time.Duration(cf.timeoutSec) * time.Second)
	fetched, err := upstream.Fetch(ctx, httpClient, rawURL, "", "", cf.maxRetries)
	if err != nil {
		return err
	}

	conc := cf.concurrency
	if conc < 1 {
		conc = 1
	}
	sem := make(chan struct{}, conc)
	content := effectiveContent(dest, fetched.Content, keepExistingFM, os.Stderr)
	rep, err := analyzeContent(ctx, name, rawURL, circuit.Options{Mode: mode, DestPath: outPath}, content, j, cache.New(""), sem, cf.noCache)
	if err != nil {
		return err
	}
	if cf.htmlOut != "" {
		if err := render.WriteHTML([]render.Report{rep}, cf.htmlOut); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "wrote HTML diff: %s\n", cf.htmlOut)
	}
	if err := emitReports(cf, []render.Report{rep}); err != nil {
		return err
	}

	if rep.Counts["BLOCK"] > 0 {
		msg := fmt.Sprintf("refusing to write %s: %d BLOCK finding(s) detected", dest, rep.Counts["BLOCK"])
		if cf.ci {
			return exitError{3, msg}
		}
		return errors.New(msg)
	}
	if dryRun {
		return nil
	}

	unlock, err := upstream.LockLockfile(cf.lockfile)
	if err != nil {
		return err
	}
	defer unlock()
	lf, err := upstream.LoadLockfile(cf.lockfile)
	if err != nil {
		return err
	}
	if err := checkLock(lf); err != nil {
		return err
	}
	written, err := writeFileIfChanged(dest, []byte(rep.AfterMD))
	if err != nil {
		return err
	}
	lf.Skills[name] = upstream.LockEntry{
		URL:            rawURL,
		Dest:           outPath,
		ETag:           fetched.ETag,
		LastModified:   fetched.LastModified,
		UpstreamSHA256: fetched.SHA256,
		CleanSHA256:    upstream.SHA256Hex(rep.AfterMD),
		Policy:         policyID(mode, j),
		UpdatedAt:      time.Now().UTC().Format(time.RFC3339),
	}
	if err := upstream.SaveLockfile(cf.lockfile, lf); err != nil {
		return err
	}
	if written {
		status(cf, "saved clean skill -> %s (tracked in %s)", dest, cf.lockfile)
	} else {
		status(cf, "unchanged skill (skipped write) -> %s (tracked in %s)", dest, cf.lockfile)
	}
	return nil
}

func runUpdate(args []string) error {
	fs := flag.NewFlagSet("update", flag.ExitOnError)
	var cf commonFlags
	bindCommon(fs, &cf)
	var dryRun, preserveFM, updateFM bool
	fs.BoolVar(&dryRun, "dry-run", false, "Check and report without writing files")
	fs.BoolVar(&preserveFM, "preserve-frontmatter", true, "Preserve existing on-disk YAML frontmatter when updating an existing skill (protects harness prompt caches)")
	fs.BoolVar(&updateFM, "update-frontmatter", false, "Overwrite on-disk YAML frontmatter with upstream changes (overrides --preserve-frontmatter)")
	if err := fs.Parse(reorderFlags(fs, args)); err != nil {
		return err
	}
	cf.expandPaths()
	if fs.NArg() > 0 {
		return fmt.Errorf("update takes no arguments; it refreshes every skill in %s", cf.lockfile)
	}
	keepExistingFM := preserveFM && !updateFM
	mode, err := circuit.ParseMode(cf.mode)
	if err != nil {
		return err
	}
	lf, err := upstream.LoadLockfile(cf.lockfile)
	if err != nil {
		return err
	}
	if len(lf.Skills) == 0 {
		status(cf, "no upstream skills tracked in %s", cf.lockfile)
		return nil
	}

	j, err := newLazyJudge(cf)
	if err != nil {
		return err
	}
	policy := policyID(mode, j)

	ctx := context.Background()
	httpClient := judge.NewHTTPClient(time.Duration(cf.timeoutSec) * time.Second)
	store := cache.New("")
	conc := cf.concurrency
	if conc < 1 {
		conc = 1
	}
	sem := make(chan struct{}, conc)
	var reports []render.Report
	var failures []string
	blocked := 0
	changed := map[string]upstream.LockEntry{}

	names := make([]string, 0, len(lf.Skills))
	for k := range lf.Skills {
		names = append(names, k)
	}
	sort.Strings(names)

	for _, name := range names {
		entry := lf.Skills[name]
		dest := upstream.ExpandPath(entry.Dest)
		// A 304 only says upstream is unchanged. Re-fetch in full when the local
		// copy is missing or edited, or the policy or frontmatter choice changed.
		etag, lastMod := entry.ETag, entry.LastModified
		onDisk, readErr := os.ReadFile(dest)
		if readErr != nil || upstream.SHA256Hex(string(onDisk)) != entry.CleanSHA256 || entry.Policy != policy || !keepExistingFM || cf.noCache {
			etag, lastMod = "", ""
		}
		fetched, err := upstream.Fetch(ctx, httpClient, entry.URL, etag, lastMod, cf.maxRetries)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", name, err))
			fmt.Fprintf(os.Stderr, "FAILED %s: %s\n", name, sanitizeTerminal(err.Error()))
			continue
		}
		if fetched.NotModified {
			status(cf, "UNCHANGED %s (304 Not Modified)", name)
			continue
		}
		content := effectiveContent(dest, fetched.Content, keepExistingFM, os.Stderr)
		rep, err := analyzeContent(ctx, name, entry.URL, circuit.Options{Mode: mode, DestPath: entry.Dest}, content, j, store, sem, cf.noCache)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", name, err))
			fmt.Fprintf(os.Stderr, "FAILED %s: %s\n", name, sanitizeTerminal(err.Error()))
			reports = append(reports, render.Report{Label: name, Source: entry.URL, Provider: j.Provider(), Model: j.Model(), Error: err.Error()})
			continue
		}
		reports = append(reports, rep)
		if rep.Counts["BLOCK"] > 0 {
			blocked++
			fmt.Fprintf(os.Stderr, "SKIPPED %s: %d BLOCK finding(s); the installed copy was left as is\n", name, rep.Counts["BLOCK"])
			continue
		}
		if dryRun {
			continue
		}
		written, err := writeFileIfChanged(dest, []byte(rep.AfterMD))
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		if !written {
			status(cf, "UNCHANGED %s (content identical; skipped write)", name)
		}
		entry.ETag = fetched.ETag
		entry.LastModified = fetched.LastModified
		entry.UpstreamSHA256 = fetched.SHA256
		entry.CleanSHA256 = upstream.SHA256Hex(rep.AfterMD)
		entry.Policy = policy
		entry.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		changed[name] = entry
	}
	// Record what succeeded first, even when other skills or reports fail. The
	// lock is held only for this short merge into the current lockfile, never
	// across network or model calls.
	if !dryRun && len(changed) > 0 {
		if err := saveEntries(cf.lockfile, changed); err != nil {
			return err
		}
	}
	if reports == nil {
		reports = []render.Report{}
	}
	if err := emitReports(cf, reports); err != nil {
		failures = append(failures, fmt.Sprintf("report: %v", err))
	}
	if cf.htmlOut != "" && len(reports) > 0 {
		if err := render.WriteHTML(reports, cf.htmlOut); err != nil {
			failures = append(failures, fmt.Sprintf("html: %v", err))
		} else {
			fmt.Fprintf(os.Stderr, "wrote HTML diff: %s\n", cf.htmlOut)
		}
	}
	if len(failures) > 0 {
		return fmt.Errorf("%d failure(s): %s", len(failures), strings.Join(failures, "; "))
	}
	if blocked > 0 {
		msg := fmt.Sprintf("%d skill(s) not updated because of BLOCK findings", blocked)
		if cf.ci {
			return exitError{3, msg}
		}
		return errors.New(msg)
	}
	return nil
}

// saveEntries merges updated entries into the lockfile as it is now, under
// the lock, so a concurrent pull's new entries survive.
func saveEntries(path string, changed map[string]upstream.LockEntry) error {
	unlock, err := upstream.LockLockfile(path)
	if err != nil {
		return err
	}
	defer unlock()
	lf, err := upstream.LoadLockfile(path)
	if err != nil {
		return err
	}
	for n, e := range changed {
		if cur, ok := lf.Skills[n]; ok && cur.URL == e.URL && cur.Dest == e.Dest {
			lf.Skills[n] = e
		}
	}
	return upstream.SaveLockfile(path, lf)
}
