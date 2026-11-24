package flac

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

const (
	blockStreamInfo    = 0
	blockVorbisComment = 4
)

// Metadata is what ReadMetadata finds in a FLAC file's metadata blocks.
type Metadata struct {
	Duration time.Duration
	// Comments are the Vorbis comments (tags) by upper-case name, values in
	// file order.
	Comments map[string][]string
	// Cover is the front cover, or the first picture if none is marked as
	// the front cover, or nil.
	Cover *Picture
}

// ReadMetadata reads the tags, cover and length of a FLAC file in one pass
// over its metadata blocks, without starting metaflac and without reading
// the audio. It is meant for reading many files quickly.
func ReadMetadata(path string) (*Metadata, error) {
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

	m := &Metadata{Comments: map[string][]string{}}
	var first *Picture
	for {
		var hdr [4]byte
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return nil, fmt.Errorf("%s: read metadata: %w", path, err)
		}
		last, typ := hdr[0]&0x80 != 0, hdr[0]&0x7f
		length := int(hdr[1])<<16 | int(hdr[2])<<8 | int(hdr[3])

		switch typ {
		case blockStreamInfo, blockVorbisComment, blockPicture:
			block := make([]byte, length)
			if _, err := io.ReadFull(r, block); err != nil {
				return nil, fmt.Errorf("%s: read metadata: %w", path, err)
			}
			switch typ {
			case blockStreamInfo:
				m.Duration = streamDuration(block)
			case blockVorbisComment:
				if err := parseComments(block, m.Comments); err != nil {
					return nil, fmt.Errorf("%s: %w", path, err)
				}
			case blockPicture:
				p, err := parsePicture(block)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", path, err)
				}
				if p.Type == PictureFrontCover && (m.Cover == nil || m.Cover.Type != PictureFrontCover) {
					m.Cover = p
				} else if first == nil {
					first = p
				}
			}
		default:
			if _, err := r.Discard(length); err != nil {
				return nil, fmt.Errorf("%s: read metadata: %w", path, err)
			}
		}
		if last {
			break
		}
	}
	if m.Cover == nil {
		m.Cover = first
	}
	return m, nil
}

// streamDuration reads the length from a STREAMINFO block; zero if the
// encoder did not record the number of samples.
func streamDuration(info []byte) time.Duration {
	if len(info) < 18 {
		return 0
	}
	// Bits 80-99: sample rate; 108-143: total samples.
	rate := int(binary.BigEndian.Uint32(info[10:14]) >> 12)
	total := int64(info[13]&0x0f)<<32 | int64(binary.BigEndian.Uint32(info[14:18]))
	if rate == 0 || total == 0 {
		return 0
	}
	return time.Duration(total) * time.Second / time.Duration(rate)
}

// parseComments decodes a VORBIS_COMMENT block (FLAC format, section 8.6),
// whose lengths, unlike the rest of FLAC, are little-endian.
func parseComments(b []byte, into map[string][]string) error {
	bad := fmt.Errorf("malformed tags block")
	str := func() (string, bool) {
		if len(b) < 4 {
			return "", false
		}
		n := binary.LittleEndian.Uint32(b)
		b = b[4:]
		if uint64(n) > uint64(len(b)) {
			return "", false
		}
		s := string(b[:n])
		b = b[n:]
		return s, true
	}
	if _, ok := str(); !ok { // vendor
		return bad
	}
	if len(b) < 4 {
		return bad
	}
	count := binary.LittleEndian.Uint32(b)
	b = b[4:]
	for range count {
		c, ok := str()
		if !ok {
			return bad
		}
		name, value, ok := strings.Cut(c, "=")
		if !ok {
			continue // not a tag; metaflac would not write one
		}
		name = strings.ToUpper(name)
		into[name] = append(into[name], value)
	}
	return nil
}
