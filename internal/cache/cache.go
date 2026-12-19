package cache

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/novarii/sklint/internal/circuit"
	"github.com/novarii/sklint/internal/jsonx"
	"github.com/novarii/sklint/internal/markdown"
	"github.com/novarii/sklint/internal/upstream"
)

type Entry struct {
	Model  string             `json:"model"`
	Scores map[string]float64 `json:"scores"`
}

// FormatVersion is bumped whenever how answers are validated changes, so
// entries written under looser rules are never reused. f2: answers must be
// complete (an older build cached missing answers as 0). f3: no key may
// repeat anywhere in a reply or entry. f4: nor repeat but for case. f5:
// "answers" and "nouls" must agree; key fields are length-prefixed. f6:
// they must agree whenever both are present, an empty or null one too.
const FormatVersion = "f6"

// namespace is sklint's own directory under the cache root; cache clear
// removes only this, so a shared root (SKLINT_CACHE_DIR) is safe.
const namespace = "sklint-judgments"

// Store provides a two-level (in-memory + disk) content-addressed cache keyed by
// provider, model, question-set version, heading, frontmatter flag, and exact block text.
type Store struct {
	dir string
	mu  sync.RWMutex
	mem map[string]Entry
}

// DefaultDir is SKLINT_CACHE_DIR (trimmed, a leading ~ or ~/ expanded, as
// SKLINT_LOCKFILE is) or the user cache directory's sklint.
func DefaultDir() string {
	if d := strings.TrimSpace(os.Getenv("SKLINT_CACHE_DIR")); d != "" {
		if d == "~" || strings.HasPrefix(d, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				d = strings.TrimRight(home, `/\`) + string(filepath.Separator) + strings.TrimPrefix(strings.TrimPrefix(d, "~"), "/")
				d = strings.TrimRight(d, `/\`)
				if d == "" {
					d = home
				}
			}
		}
		return d
	}
	base, err := os.UserCacheDir()
	if err != nil || base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".cache")
	}
	return filepath.Join(base, "sklint")
}

func New(dir string) *Store {
	if dir == "" {
		dir = DefaultDir()
	}
	// Resolved physically (symlinks before `..`, as the OS does) before the
	// namespace is joined: Join would collapse `link/..` lexically, and
	// reads, writes and clear would land elsewhere than the OS path.
	dir = upstream.Canonical(dir)
	return &Store{dir: dir, mem: make(map[string]Entry, 256)}
}

var sanitizeReplacer = strings.NewReplacer("/", "_", "\\", "_", ":", "_", " ", "_")

// sanitize maps a provider or model name into a single safe path segment that
// can never traverse directories (never empty, ".", "..", or all dots).
func sanitize(s string) string {
	s = sanitizeReplacer.Replace(strings.TrimSpace(s))
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '_'
		}
		return r
	}, s)
	if s == "" {
		return "_"
	}
	if strings.Trim(s, ".") == "" {
		return "_" + s
	}
	return s
}

func Key(provider, model string, b markdown.Block) string {
	h := sha256.New()
	// Fields are streamed into the hash, each after its length, in this
	// fixed order: no byte inside a field can pass for a boundary.
	for _, field := range [...]string{
		FormatVersion + circuit.QuestionsVersion,
		provider,
		model,
		b.SkillName,
		b.SkillDescription,
		b.Heading,
		string(b.Kind),
		b.Text,
	} {
		h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(field))))
		h.Write([]byte(field))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (s *Store) pathFor(provider, model, key string) string {
	return filepath.Join(s.dir, namespace, FormatVersion+"-"+circuit.QuestionsVersion, sanitize(provider), sanitize(model), key[:2], key+".json")
}

func (s *Store) Get(provider, model, key string) (Entry, bool) {
	s.mu.RLock()
	if e, ok := s.mem[key]; ok {
		s.mu.RUnlock()
		return e, true
	}
	s.mu.RUnlock()

	raw, err := os.ReadFile(s.pathFor(provider, model, key))
	if err != nil {
		return Entry{}, false
	}
	// Decode strictly: a null or missing probability is not a zero, and a
	// question scored twice is not an answer.
	var strict struct {
		Model  string          `json:"model"`
		Scores json.RawMessage `json:"scores"`
	}
	var scores map[string]*float64
	if jsonx.UniqueKeys(raw) != nil || json.Unmarshal(raw, &strict) != nil || json.Unmarshal(strict.Scores, &scores) != nil {
		return Entry{}, false
	}
	e := Entry{Model: strict.Model, Scores: make(map[string]float64, len(scores))}
	for k, v := range scores {
		if v == nil {
			return Entry{}, false
		}
		e.Scores[k] = *v
	}
	s.mu.Lock()
	s.mem[key] = e
	s.mu.Unlock()
	return e, true
}

func (s *Store) Put(provider, model, key string, e Entry) {
	s.mu.Lock()
	s.mem[key] = e
	s.mu.Unlock()

	p := s.pathFor(provider, model, key)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return
	}
	f, err := os.CreateTemp(filepath.Dir(p), ".entry.*.tmp")
	if err != nil {
		return
	}
	_, werr := f.Write(raw)
	cerr := f.Close()
	// Never leave a temp file behind, whichever step failed.
	if werr != nil || cerr != nil || os.Rename(f.Name(), p) != nil {
		_ = os.Remove(f.Name())
	}
}

func (s *Store) Clear() error {
	s.mu.Lock()
	s.mem = make(map[string]Entry)
	s.mu.Unlock()
	// Only sklint's own namespace; never anything else under the root, which
	// may be shared with other tools.
	return os.RemoveAll(filepath.Join(s.dir, namespace))
}

// Singleflight deduplicates concurrent identical block evaluations in the same run.
type flight struct {
	wg  sync.WaitGroup
	val Entry
	err error
}

type Group struct {
	mu sync.Mutex
	m  map[string]*flight
}

func (g *Group) Do(key string, fn func() (Entry, error)) (Entry, error) {
	g.mu.Lock()
	if g.m == nil {
		g.m = make(map[string]*flight)
	}
	if f, ok := g.m[key]; ok {
		g.mu.Unlock()
		f.wg.Wait()
		return f.val, f.err
	}
	f := &flight{}
	f.wg.Add(1)
	g.m[key] = f
	g.mu.Unlock()

	// Released however fn ends (a panic too), so no waiter hangs and the
	// key is free for the next call.
	defer func() {
		g.mu.Lock()
		delete(g.m, key)
		g.mu.Unlock()
		f.wg.Done()
	}()
	f.val, f.err = fn()
	return f.val, f.err
}
