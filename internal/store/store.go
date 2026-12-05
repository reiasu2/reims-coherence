package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/reiasu2/reims-coherence/internal/protocol"
)

const minPort, maxPort = 38420, 39420
const maxWindowLayouts = 64

var filesMu sync.Mutex

type Config struct {
	Port  int    `json:"port"`
	Token string `json:"token"`
}

type State struct {
	PinnedBundleIDs []string                `json:"pinnedBundleIds"`
	CustomApps      []protocol.CustomApp    `json:"customApps"`
	Preferences     protocol.Preferences    `json:"preferences"`
	WindowLayouts   []protocol.WindowLayout `json:"windowLayouts,omitempty"`
}

type Store struct {
	dir    string
	config Config
}

func Open(dataDir string) (*Store, error) {
	if dataDir == "" {
		return nil, errors.New("missing data directory")
	}
	filesMu.Lock()
	defer filesMu.Unlock()
	path := filepath.Join(dataDir, "config.json")
	config, err := readJSON[Config](path)
	if errors.Is(err, os.ErrNotExist) {
		port, err := rand.Int(rand.Reader, big.NewInt(maxPort-minPort+1))
		if err != nil {
			return nil, err
		}
		token := make([]byte, 32)
		if _, err := rand.Read(token); err != nil {
			return nil, err
		}
		config = Config{Port: minPort + int(port.Int64()), Token: hex.EncodeToString(token)}
		if err := writeJSON(path, config); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	if err := validateConfig(path, config); err != nil {
		return nil, err
	}
	return &Store{dir: dataDir, config: config}, nil
}

func ReadConfig(dataDir string) (Config, error) {
	if dataDir == "" {
		return Config{}, errors.New("missing data directory")
	}
	path := filepath.Join(dataDir, "config.json")
	config, err := readJSON[Config](path)
	if err != nil {
		return Config{}, err
	}
	return config, validateConfig(path, config)
}

func validateConfig(path string, config Config) error {
	token, err := hex.DecodeString(config.Token)
	if config.Port < minPort || config.Port > maxPort || err != nil || len(token) != 32 {
		return fmt.Errorf("invalid configuration in %s", path)
	}
	return nil
}

func (s *Store) Dir() string {
	return s.dir
}

func (s *Store) Config() Config {
	return s.config
}

func (s *Store) LoadState() (State, error) {
	filesMu.Lock()
	defer filesMu.Unlock()
	return s.loadState()
}

// UpdateState serializes read-modify-write operations across Store handles.
// The callback edits the supplied state and must return before calling Store methods.
func (s *Store) UpdateState(update func(*State) error) (State, error) {
	filesMu.Lock()
	defer filesMu.Unlock()
	state, err := s.loadState()
	if err != nil {
		return State{}, err
	}
	if err := update(&state); err != nil {
		return State{}, err
	}
	state.normalizeLists()
	if err := writeJSON(filepath.Join(s.dir, "state.json"), state); err != nil {
		return State{}, err
	}
	return state, nil
}

func (s *Store) loadState() (State, error) {
	state, err := readJSON[State](filepath.Join(s.dir, "state.json"))
	if errors.Is(err, os.ErrNotExist) {
		state.Preferences = protocol.Preferences{WindowStyle: "native", InputMode: "host_ime", CtrlToCmd: true}
	} else if err != nil {
		return State{}, err
	}
	state.normalizeLists()
	return state, nil
}

func (s *State) normalizeLists() {
	if s.PinnedBundleIDs == nil {
		s.PinnedBundleIDs = []string{}
	}
	if s.CustomApps == nil {
		s.CustomApps = []protocol.CustomApp{}
	}
	layouts := make([]protocol.WindowLayout, 0, min(len(s.WindowLayouts), maxWindowLayouts))
	seen := make(map[string]struct{}, cap(layouts))
	for i := len(s.WindowLayouts) - 1; i >= 0 && len(layouts) < maxWindowLayouts; i-- {
		layout := s.WindowLayouts[i]
		if _, ok := seen[layout.Key]; !ok {
			layouts = append(layouts, layout)
			seen[layout.Key] = struct{}{}
		}
	}
	slices.Reverse(layouts)
	s.WindowLayouts = layouts
}

func readJSON[T Config | State](path string) (T, error) {
	var zero T
	raw, err := os.ReadFile(path)
	if err != nil {
		return zero, err
	}
	var value *T
	if err := json.Unmarshal(raw, &value); err != nil {
		return zero, fmt.Errorf("read %s: %w", path, err)
	}
	if value == nil {
		return zero, fmt.Errorf("read %s: expected a JSON object", path)
	}
	return *value, nil
}

func writeJSON[T Config | State](path string, value T) error {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	_, writeErr := tmp.Write(append(raw, '\n'))
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		return errors.Join(err, os.Remove(tmp.Name()))
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return errors.Join(err, os.Remove(tmp.Name()))
	}
	defer root.Close()
	if err := root.Rename(filepath.Base(tmp.Name()), filepath.Base(path)); err != nil {
		return errors.Join(err, root.Remove(filepath.Base(tmp.Name())))
	}
	return nil
}
