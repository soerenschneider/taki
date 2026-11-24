// Package collection is the permanent music library albums are moved to,
// laid out as <root>/<genre>/<artist>/<year> - <album>/.
package collection

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// ErrExists means the destination folder is already there; albums are never
// merged into an existing folder.
var ErrExists = errors.New("destination already exists")

type Collection struct {
	root string
}

// Open checks that root is an existing directory. It is never created: a
// missing library is more likely a typo or an unmounted disk than a wish to
// start a new one.
func Open(root string) (*Collection, error) {
	info, err := os.Stat(root)
	if err != nil {
		return nil, fmt.Errorf("library dir: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("library dir %s is not a directory", root)
	}
	return &Collection{root: root}, nil
}

func (c *Collection) Root() string { return c.root }

type Genre struct {
	Name    string
	Artists []string
}

// Genres lists the genre folders and the artist folders in each, sorted.
// Hidden entries are skipped.
func (c *Collection) Genres() ([]Genre, error) {
	names, err := subdirs(c.root)
	if err != nil {
		return nil, err
	}
	genres := make([]Genre, len(names))
	for i, name := range names {
		artists, err := subdirs(filepath.Join(c.root, name))
		if err != nil {
			return nil, err
		}
		genres[i] = Genre{Name: name, Artists: artists}
	}
	return genres, nil
}

// Albums lists the album folders in an artist's folder.
func (c *Collection) Albums(genre, artist string) ([]string, error) {
	return subdirs(filepath.Join(c.root, genre, artist))
}

func subdirs(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read library: %w", err)
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			names = append(names, e.Name())
		}
	}
	slices.SortFunc(names, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	return names, nil
}

// separators are characters that split a name, which file names cannot or
// should not hold: "Life // Lost" and "A Plea: A Promise" become "Life -
// Lost" and "A Plea - A Promise", "AC/DC" becomes "AC-DC".
var separators = regexp.MustCompile(`\s*[/\\:|]+\s*`)

// emptyParens and spacedParens tidy brackets whose content was dropped.
var (
	emptyParens  = regexp.MustCompile(`\(\s*\)`)
	spacedParens = regexp.MustCompile(`\(\s+|\s+\)`)
)

// Component turns a tag value into a folder or file name in plain ASCII
// and German letters, which works with every file system and tool:
// separators become "-" (" - " where spaced), accented letters plain ones
// ("Ça" → "Ca", "Rā" → "Ra") except for umlauts and ß, typographic quotes
// and dashes their ASCII forms, other brackets parentheses, and every other
// punctuation or symbol, such as ! ? # * &, is dropped: what is left are
// letters, digits, spaces and - ( ) ' , . Letters of other scripts, such as
// Cyrillic, are kept, as they have no plain form. Runs of spaces are
// collapsed, and surrounding spaces and trailing dots are trimmed.
func Component(s string) (string, error) {
	s = separators.ReplaceAllStringFunc(norm.NFC.String(s), func(m string) string {
		if strings.TrimSpace(m) != m {
			return " - "
		}
		return "-"
	})
	s = strings.Map(func(r rune) rune {
		switch {
		case r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r)):
			return r
		case strings.ContainsRune(" -()',.", r):
			return r
		case r == '"':
			return '\''
		case r == '[' || r == '{':
			return '('
		case r == ']' || r == '}':
			return ')'
		case unicode.IsSpace(r):
			return ' '
		case r >= utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r)):
			return r // another script
		}
		return -1
	}, plain(s, germanLetters))
	s = emptyParens.ReplaceAllString(s, "")
	s = spacedParens.ReplaceAllStringFunc(s, strings.TrimSpace)
	s = strings.TrimRight(strings.Join(strings.Fields(s), " "), ". ")
	switch {
	case s == "" || s == "." || s == "..":
		return "", errors.New("is empty")
	case len(s) > 255:
		return "", errors.New("is longer than 255 bytes")
	}
	return s, nil
}

// germanLetters are kept by Component.
const germanLetters = "äöüÄÖÜßẞ"

// plain turns Latin letters with accents and typographic characters into
// their ASCII forms, except for the letters in keep: "Björk" → "Bjork",
// "Ágætis" → "Agaetis", "’" → "'", "–" → "-", "…" → "...". Other
// characters are left alone.
func plain(s, keep string) string {
	var b strings.Builder
	for _, c := range norm.NFC.String(s) {
		if strings.ContainsRune(keep, c) {
			b.WriteRune(c)
			continue
		}
		for _, r := range norm.NFKD.String(string(c)) {
			if unicode.Is(unicode.Mn, r) {
				continue // an accent, split off its letter
			}
			if to, ok := plainForms[r]; ok {
				b.WriteString(to)
			} else {
				b.WriteRune(r)
			}
		}
	}
	return norm.NFC.String(b.String())
}

// plainForms are the letters and marks that do not decompose into ASCII.
var plainForms = map[rune]string{
	'ß': "ss", 'ẞ': "SS", 'æ': "ae", 'Æ': "AE", 'œ': "oe", 'Œ': "OE",
	'ø': "o", 'Ø': "O", 'ł': "l", 'Ł': "L", 'đ': "d", 'Đ': "D",
	'ð': "d", 'Ð': "D", 'þ': "th", 'Þ': "Th", 'ı': "i", 'ħ': "h", 'Ħ': "H",
	'‘': "'", '’': "'", '‚': "'", '‛': "'", '′': "'", '`': "'", '´': "'",
	'“': "'", '”': "'", '„': "'", '″': "'", '«': "'", '»': "'",
	'‐': "-", '‑': "-", '‒': "-", '–': "-", '—': "-", '―': "-", '−': "-",
}

// SameName reports whether two folder or file names differ only in what
// Component cleans and in the characters other programs replace or leave
// out, so a name made by another program, or by taki under older rules,
// still counts as right: "Life Lost" or "Life - Lost" for "Life // Lost",
// "Armageddon_" or "Armageddon?" for "Armageddon", "Im" for "I'm", "Te Rā"
// for "Te Ra", "(Ah! Ça ira!)" for "(Ah Ca ira)", "Bjork" for "Björk",
// "Simon & Garfunkel" for "Simon Garfunkel". Anything else, such as
// case or "01." for "01 -", must match.
func SameName(a, b string) bool {
	return fileKey(a) == fileKey(b)
}

// fileKey reduces a name to its plain letters and digits, the spaces
// between them and the punctuation Component keeps; separators and the
// "-" and "_" they are often replaced by count as spaces, and apostrophes
// as nothing.
func fileKey(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case strings.ContainsRune("/\\:*?\"<>|-_", r) || unicode.IsSpace(r):
			return ' '
		case r == '\'':
			return -1
		case unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("(),.", r):
			return r
		}
		return -1
	}, plain(s, ""))
	// Like Component, without trailing dots, which some systems refuse.
	return strings.TrimRight(strings.Join(strings.Fields(s), " "), ". ")
}

// Key reduces a name for loose matching, so that "Bjork", "björk" and
// "BJÖRK" match, as do "The Beatles" and "Beatles", or "Simon & Garfunkel"
// and "Simon and Garfunkel".
func Key(s string) string {
	s = strings.ToLower(norm.NFKD.String(s))
	s = strings.TrimPrefix(strings.TrimSpace(s), "the ")
	s = strings.ReplaceAll(s, "&", "and")
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Exists reports whether rel exists inside the library. On a
// case-insensitive file system, a folder differing only in case counts.
func (c *Collection) Exists(rel string) bool {
	return pathExists(filepath.Join(c.root, rel))
}

// Move moves the album folder src to rel inside the library and returns the
// new absolute path. Within one file system that is a single rename. Across
// file systems every file is copied into a hidden folder next to the
// destination, read back and compared by SHA-256, and only then is the
// folder renamed into place and the source deleted.
func (c *Collection) Move(src, rel string) (string, error) {
	if !filepath.IsLocal(rel) {
		return "", fmt.Errorf("invalid destination %q", rel)
	}
	dest := filepath.Join(c.root, rel)
	if pathExists(dest) {
		return "", fmt.Errorf("%s: %w", rel, ErrExists)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", err
	}

	err := os.Rename(src, dest)
	if err == nil {
		return dest, nil
	}
	if !errors.Is(err, syscall.EXDEV) {
		return "", err
	}
	if err := copyVerified(src, dest); err != nil {
		return "", err
	}
	return dest, nil
}

func copyVerified(src, dest string) error {
	tmp := filepath.Join(filepath.Dir(dest), "."+filepath.Base(dest)+".taki-partial")
	// A leftover is from an interrupted move of ours; its name is ours alone.
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	if err := os.Mkdir(tmp, 0o755); err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(tmp)
		}
	}()

	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	var copied []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if !e.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", e.Name())
		}
		if err := copyFile(filepath.Join(src, e.Name()), filepath.Join(tmp, e.Name())); err != nil {
			return fmt.Errorf("copy %s: %w", e.Name(), err)
		}
		copied = append(copied, e.Name())
	}

	// Checked again: copying can take a while.
	if pathExists(dest) {
		return fmt.Errorf("%s: %w", dest, ErrExists)
	}
	if err := os.Rename(tmp, dest); err != nil {
		return err
	}
	ok = true

	// Only now that the verified copy is in place is the source removed. A
	// folder that still holds hidden leftovers is kept rather than deleted
	// with contents nobody looked at.
	for _, name := range copied {
		if err := os.Remove(filepath.Join(src, name)); err != nil {
			return fmt.Errorf("album copied to %s, but removing the original failed: %w", dest, err)
		}
	}
	_ = os.Remove(src)
	return nil
}

func pathExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// copyFile copies src to dst, syncs it, and compares the SHA-256 of what was
// read with what is on disk afterwards.
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	info, err := in.Stat()
	if err != nil {
		return err
	}

	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
	if err != nil {
		return err
	}
	srcHash := sha256.New()
	if _, err := io.Copy(out, io.TeeReader(in, srcHash)); err != nil {
		_ = out.Close() // the copy failed already
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close() // the copy failed already
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}

	dstHash, err := hashFile(dst)
	if err != nil {
		return err
	}
	if string(dstHash) != string(srcHash.Sum(nil)) {
		return errors.New("copy does not match the original")
	}
	return os.Chtimes(dst, info.ModTime(), info.ModTime())
}

func hashFile(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}
