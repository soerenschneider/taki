package flac

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"time"
)

// Duration returns the length of the audio, from the STREAMINFO block every
// FLAC file starts with. It is zero if the encoder did not record the
// number of samples.
func Duration(path string) (time.Duration, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()

	// "fLaC", a block header, then STREAMINFO's 34 bytes.
	var buf [4 + 4 + 34]byte
	if _, err := io.ReadFull(f, buf[:]); err != nil || string(buf[:4]) != "fLaC" {
		return 0, fmt.Errorf("%s: not a FLAC file", path)
	}
	if buf[4]&0x7f != 0 {
		return 0, fmt.Errorf("%s: STREAMINFO is not the first block", path)
	}
	info := buf[8:]
	// Bits 80-99: sample rate; 108-143: total samples.
	rate := int(binary.BigEndian.Uint32(info[10:14]) >> 12)
	total := int64(info[13]&0x0f)<<32 | int64(binary.BigEndian.Uint32(info[14:18]))
	if rate == 0 || total == 0 {
		return 0, nil
	}
	return time.Duration(total) * time.Second / time.Duration(rate), nil
}
