package credentials

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/soerenschneider/taki/internal/deezer"
)

func TestStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".taki", "arl.json")

	s, err := Open(path, "env-arl")
	if err != nil {
		t.Fatal(err)
	}
	if s.ARL() != "env-arl" || s.Status().Source != Environment {
		t.Fatalf("want environment ARL, got %q %v", s.ARL(), s.Status())
	}

	acct := deezer.Account{ID: 7, Name: "me", Premium: true}
	if err := s.Save("saved-arl", acct); err != nil {
		t.Fatal(err)
	}
	if s.ARL() != "saved-arl" {
		t.Fatalf("saved ARL must take precedence, got %q", s.ARL())
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("ARL file mode %o, want 600", perm)
	}

	reopened, err := Open(path, "")
	if err != nil {
		t.Fatal(err)
	}
	if st := reopened.Status(); reopened.ARL() != "saved-arl" || st.Source != Saved || *st.Account != acct {
		t.Fatalf("not persisted: %q %+v", reopened.ARL(), st)
	}

	if err := reopened.Delete(); err != nil {
		t.Fatal(err)
	}
	if reopened.ARL() != "" || reopened.Status().Source != None {
		t.Fatalf("not deleted: %q", reopened.ARL())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("file still there: %v", err)
	}
}
