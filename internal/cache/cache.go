package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/novarii/sklint/internal/circuit"
	"github.com/novarii/sklint/internal/markdown"
)

type Entry struct {
	Model  string             `json:"model"`
	Scores map[string]float64 `json:"scores"`
}

// Store provides a two-level (in-memory + disk) content-addressed cache keyed by
// provider, model, question-set version, heading, frontmatter flag, and exact block text.
type Store struct {
	dir string
	mu  sync.RWMutex
	mem map[string]Entry
}

func DefaultDir() string {
	if d := os.Getenv("SKLINT_CACHE_DIR"); d != "" {
		if strings.HasPrefix(d, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				d = filepath.Join(home, d[2:])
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
	return &Store{dir: dir, mem: make(map[string]Entry, 256)}
}

func sanitize(s string) string {
	r := strings.NewReplacer("/", "_", "\\", "_", ":", "_", " ", "_")
	return r.Replace(s)
}

func Key(provider, model string, b markdown.Block) string {
	h := sha256.New()
	h.Write([]byte(circuit.QuestionsVersion))
	h.Write([]byte{0})
	h.Write([]byte(provider))
	h.Write([]byte{0})
	h.Write([]byte(model))
	h.Write([]byte{0})
	h.Write([]byte(b.SkillName))
	h.Write([]byte{0})
	h.Write([]byte(b.SkillDescription))
	h.Write([]byte{0})
	h.Write([]byte(b.Heading))
	h.Write([]byte{0})
	h.Write([]byte(b.Kind))
	h.Write([]byte{0})
	h.Write([]byte(b.Text))
	return hex.EncodeToString(h.Sum(nil))
}

func (s *Store) pathFor(provider, model, key string) string {
	return filepath.Join(s.dir, circuit.QuestionsVersion, sanitize(provider), sanitize(model), key[:2], key+".json")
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
	var e Entry
	if err := json.Unmarshal(raw, &e); err != nil {
		return Entry{}, false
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
	if cerr := f.Close(); werr == nil && cerr == nil {
		_ = os.Rename(f.Name(), p)
	} else {
		_ = os.Remove(f.Name())
	}
}

func (s *Store) Clear() error {
	s.mu.Lock()
	s.mem = make(map[string]Entry)
	s.mu.Unlock()
	// Only sklint's own entries: version directories (v1, v2, ...) under the
	// cache root. Never the root itself, which a user may share with other tools.
	ents, err := os.ReadDir(s.dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range ents {
		if e.IsDir() && versionDirRe.MatchString(e.Name()) {
			if err := os.RemoveAll(filepath.Join(s.dir, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

var versionDirRe = regexp.MustCompile(`^v\d+$`)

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

	f.val, f.err = fn()
	f.wg.Done()

	g.mu.Lock()
	delete(g.m, key)
	g.mu.Unlock()
	return f.val, f.err
}
