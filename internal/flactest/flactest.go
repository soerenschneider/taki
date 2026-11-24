// Package flactest writes real FLAC files for tests, with the flac binary.
package flactest

import (
	"encoding/binary"
	"math"
	"os"
	"os/exec"
	"testing"
)

// Write encodes a second of a sine tone at rate into a FLAC file with the
// flac binary, skipping the test without it.
func Write(t testing.TB, path string, rate int, amplitude float64) {
	t.Helper()
	bin, err := exec.LookPath("flac")
	if err != nil {
		t.Skip("flac not installed")
	}
	// A mono 16-bit WAV.
	samples := make([]byte, 2*rate)
	for i := range rate {
		v := int16(amplitude * math.MaxInt16 * math.Sin(2*math.Pi*440*float64(i)/float64(rate)))
		binary.LittleEndian.PutUint16(samples[2*i:], uint16(v))
	}
	le32 := func(v int) []byte { return binary.LittleEndian.AppendUint32(nil, uint32(v)) }
	le16 := func(v int) []byte { return binary.LittleEndian.AppendUint16(nil, uint16(v)) }
	var wav []byte
	wav = append(wav, "RIFF"...)
	wav = append(wav, le32(36+len(samples))...)
	wav = append(wav, "WAVEfmt "...)
	wav = append(wav, le32(16)...)
	wav = append(wav, le16(1)...) // PCM
	wav = append(wav, le16(1)...) // mono
	wav = append(wav, le32(rate)...)
	wav = append(wav, le32(2*rate)...)
	wav = append(wav, le16(2)...)
	wav = append(wav, le16(16)...)
	wav = append(wav, "data"...)
	wav = append(wav, le32(len(samples))...)
	wav = append(wav, samples...)
	src := path + ".wav"
	if err := os.WriteFile(src, wav, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(bin, "-s", "-f", "-o", path, src).CombinedOutput(); err != nil {
		t.Fatalf("flac: %v: %s", err, out)
	}
	if err := os.Remove(src); err != nil {
		t.Fatal(err)
	}
}
