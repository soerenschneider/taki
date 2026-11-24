// Package credentials stores the Deezer ARL cookie used for downloads.
package credentials

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/soerenschneider/taki/internal/deezer"
)

type Source string

const (
	Saved       Source = "saved"
	Environment Source = "environment"
	None        Source = "none"
)

type Status struct {
	Source  Source
	Account *deezer.Account // known only for a saved ARL
	SavedAt *time.Time
}

type saved struct {
	ARL     string         `json:"arl"`
	Account deezer.Account `json:"account"`
	SavedAt time.Time      `json:"savedAt"`
}

// Store keeps the ARL in a file readable only by the server's user. A saved
// ARL takes precedence over the one from the environment.
type Store struct {
	path string
	env  string

	mu    sync.Mutex
	saved *saved
}

func Open(path, envARL string) (*Store, error) {
	s := &Store{path: path, env: envARL}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read ARL: %w", err)
	}
	var v saved
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	s.saved = &v
	return s, nil
}

// ARL returns the cookie to use, or "" if none is configured.
func (s *Store) ARL() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.saved != nil {
		return s.saved.ARL
	}
	return s.env
}

func (s *Store) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.saved != nil:
		acct, at := s.saved.Account, s.saved.SavedAt
		return Status{Source: Saved, Account: &acct, SavedAt: &at}
	case s.env != "":
		return Status{Source: Environment}
	default:
		return Status{Source: None}
	}
}

// Save stores an ARL that has already been checked with Deezer.
func (s *Store) Save(arl string, acct deezer.Account) error {
	v := &saved{ARL: arl, Account: acct, SavedAt: time.Now().UTC()}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.write(v); err != nil {
		return err
	}
	s.saved = v
	return nil
}

// write stores v in the file atomically, readable only by the owner. s.mu
// must be held.
func (s *Store) write(v *saved) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// UpdateAccount refreshes the account details of the saved ARL after a
// background check, keeping when it was saved. It does nothing if arl is no
// longer the saved one or the details are unchanged.
func (s *Store) UpdateAccount(arl string, acct deezer.Account) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.saved == nil || s.saved.ARL != arl || s.saved.Account == acct {
		return nil
	}
	v := *s.saved
	v.Account = acct
	if err := s.write(&v); err != nil {
		return err
	}
	s.saved = &v
	return nil
}

// Delete removes the saved ARL; the environment's, if any, applies again.
func (s *Store) Delete() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.Remove(s.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	s.saved = nil
	return nil
}
