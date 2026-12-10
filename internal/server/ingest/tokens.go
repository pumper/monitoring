package ingest

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

// TokenFile format (mode 0600):
//
//	agents:
//	  - node_id: pbx-01
//	    sha256: <hex sha256 of the token>   # preferred: no plaintext on the server
//	    # token: <plaintext>                # accepted, discouraged
//	    revoked: false
//
// Several entries per node allow rotation (old and new token valid together).
type TokenFile struct {
	Agents []struct {
		NodeID  string `yaml:"node_id"`
		SHA256  string `yaml:"sha256"`
		Token   string `yaml:"token"`
		Revoked bool   `yaml:"revoked"`
	} `yaml:"agents"`
}

type tokenEntry struct {
	node string
	hash [32]byte
}

// Tokens is a reloadable set of per-agent tokens.
type Tokens struct {
	mu      sync.RWMutex
	entries []tokenEntry
	path    string
	mtime   time.Time
}

// LoadTokens reads the token file.
func LoadTokens(path string) (*Tokens, error) {
	t := &Tokens{path: path}
	return t, t.Reload()
}

// Reload re-reads the file if it changed (revocation without restart).
func (t *Tokens) Reload() error {
	st, err := os.Stat(t.path)
	if err != nil {
		return err
	}
	if st.Mode().Perm()&0o022 != 0 && os.Getenv("MONITORING_ALLOW_LOOSE_SECRET_PERMS") != "1" {
		return fmt.Errorf("%s must not be group- or world-writable", t.path)
	}
	t.mu.RLock()
	same := st.ModTime().Equal(t.mtime)
	t.mu.RUnlock()
	if same {
		return nil
	}
	b, err := os.ReadFile(t.path)
	if err != nil {
		return err
	}
	es, err := ParseTokens(b)
	if err != nil {
		return err
	}
	t.mu.Lock()
	t.entries, t.mtime = es, st.ModTime()
	t.mu.Unlock()
	return nil
}

// ParseTokens parses token YAML.
func ParseTokens(b []byte) ([]tokenEntry, error) {
	var f TokenFile
	if err := yaml.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	var es []tokenEntry
	for _, a := range f.Agents {
		if a.Revoked {
			continue
		}
		if a.NodeID == "" {
			return nil, errors.New("token entry without node_id")
		}
		var h [32]byte
		switch {
		case a.SHA256 != "":
			raw := strings.ToLower(strings.TrimSpace(a.SHA256))
			if len(raw) != 64 {
				return nil, fmt.Errorf("node %s: sha256 must be 64 hex chars", a.NodeID)
			}
			b, err := hex.DecodeString(raw)
			if err != nil {
				return nil, fmt.Errorf("node %s: bad sha256", a.NodeID)
			}
			copy(h[:], b)
		case len(a.Token) >= 24:
			h = sha256.Sum256([]byte(a.Token))
		default:
			return nil, fmt.Errorf("node %s: token missing or shorter than 24 characters", a.NodeID)
		}
		es = append(es, tokenEntry{node: a.NodeID, hash: h})
	}
	return es, nil
}

// NewStaticTokens is for tests.
func NewStaticTokens(m map[string]string) *Tokens {
	t := &Tokens{}
	for node, tok := range m {
		t.entries = append(t.entries, tokenEntry{node: node, hash: sha256.Sum256([]byte(tok))})
	}
	return t
}

// Authenticate returns the node id bound to the bearer token. All entries
// are compared in constant time to avoid timing leaks.
func (t *Tokens) Authenticate(bearer string) (string, bool) {
	h := sha256.Sum256([]byte(bearer))
	t.mu.RLock()
	defer t.mu.RUnlock()
	node := ""
	for _, e := range t.entries {
		if subtle.ConstantTimeCompare(h[:], e.hash[:]) == 1 {
			node = e.node
		}
	}
	return node, node != ""
}
