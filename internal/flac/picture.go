package flac

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
)

// PictureFrontCover is the FLAC picture type of a front cover.
const PictureFrontCover = 3

// Picture is a picture embedded in a FLAC file's metadata.
type Picture struct {
	Type          uint32
	MIME          string
	Width, Height int
	Data          []byte
}

const (
	blockPicture = 6
	maxBlockLen  = 1<<24 - 1 // block lengths are 24 bits
)

// FrontCover returns the file's front cover, or its first picture if none
// is marked as the front cover, or nil if it has no picture. It reads only
// the metadata blocks at the start of the file.
func FrontCover(path string) (*Picture, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	r := bufio.NewReader(f)

	magic := make([]byte, 4)
	if _, err := io.ReadFull(r, magic); err != nil || string(magic) != "fLaC" {
		return nil, fmt.Errorf("%s: not a FLAC file", path)
	}

	var first *Picture
	for {
		var hdr [4]byte
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return nil, fmt.Errorf("%s: read metadata: %w", path, err)
		}
		last, typ := hdr[0]&0x80 != 0, hdr[0]&0x7f
		length := int(hdr[1])<<16 | int(hdr[2])<<8 | int(hdr[3])

		if typ == blockPicture {
			block := make([]byte, length)
			if _, err := io.ReadFull(r, block); err != nil {
				return nil, fmt.Errorf("%s: read picture: %w", path, err)
			}
			p, err := parsePicture(block)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", path, err)
			}
			if p.Type == PictureFrontCover {
				return p, nil
			}
			if first == nil {
				first = p
			}
		} else if _, err := r.Discard(length); err != nil {
			return nil, fmt.Errorf("%s: read metadata: %w", path, err)
		}
		if last {
			return first, nil
		}
	}
}

// parsePicture decodes a PICTURE metadata block (FLAC format, section 8.8).
func parsePicture(b []byte) (*Picture, error) {
	bad := errors.New("malformed picture block")
	u32 := func() (uint32, bool) {
		if len(b) < 4 {
			return 0, false
		}
		v := binary.BigEndian.Uint32(b)
		b = b[4:]
		return v, true
	}
	bytes := func() ([]byte, bool) {
		n, ok := u32()
		if !ok || uint64(n) > uint64(len(b)) {
			return nil, false
		}
		v := b[:n]
		b = b[n:]
		return v, true
	}

	var p Picture
	var ok bool
	if p.Type, ok = u32(); !ok {
		return nil, bad
	}
	mime, ok := bytes()
	if !ok {
		return nil, bad
	}
	p.MIME = string(mime)
	if _, ok = bytes(); !ok { // description
		return nil, bad
	}
	w, ok1 := u32()
	h, ok2 := u32()
	_, ok3 := u32() // colour depth
	_, ok4 := u32() // palette size
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return nil, bad
	}
	p.Width, p.Height = int(w), int(h)
	if p.Data, ok = bytes(); !ok || len(p.Data) == 0 {
		return nil, bad
	}
	return &p, nil
}
