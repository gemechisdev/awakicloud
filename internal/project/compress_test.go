package project

import (
	"bytes"
	"crypto/rand"
	"io"
	"testing"
)

func TestCompressArchiveRoundTrip(t *testing.T) {
	// Highly compressible payload, well over the compression threshold.
	payload := bytes.Repeat([]byte("awaki project archive content "), 100000) // ~2.9 MB

	compressed := CompressArchive(payload)
	if !isGzipped(compressed) {
		t.Fatalf("expected gzip wrapping for a %d-byte compressible archive", len(payload))
	}
	if len(compressed) >= len(payload) {
		t.Fatalf("compression made it bigger: %d vs %d", len(compressed), len(payload))
	}

	got, err := DecompressArchive(compressed)
	if err != nil {
		t.Fatalf("decompress: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("round trip mismatch: got %d bytes, want %d", len(got), len(payload))
	}
}

func TestCompressArchiveSmallPassthrough(t *testing.T) {
	small := []byte("tiny zip")
	if got := CompressArchive(small); !bytes.Equal(got, small) {
		t.Fatalf("small archives must pass through uncompressed, got %d bytes", len(got))
	}
}

func TestCompressArchiveIncompressiblePassthrough(t *testing.T) {
	// Random data: gzip framing would only add bytes.
	big := make([]byte, 2<<20)
	if _, err := io.ReadFull(rand.Reader, big); err != nil {
		t.Fatalf("rand: %v", err)
	}
	got := CompressArchive(big)
	if !bytes.Equal(got, big) {
		t.Fatalf("incompressible archive should ship as-is (got %d bytes vs %d)", len(got), len(big))
	}
}

func TestDecompressArchiveLegacyPlainZip(t *testing.T) {
	// Archives uploaded before compression existed are plain zips and must
	// restore unchanged.
	plain := []byte{0x50, 0x4b, 0x03, 0x04, 0x00, 0x01, 0x02} // PK\x03\x04...
	got, err := DecompressArchive(plain)
	if err != nil {
		t.Fatalf("legacy passthrough failed: %v", err)
	}
	if !bytes.Equal(got, plain) {
		t.Fatal("legacy archive was modified by DecompressArchive")
	}
}

func TestDecompressArchiveCorruptGzip(t *testing.T) {
	corrupt := []byte{0x1f, 0x8b, 0xff, 0xff, 0x00, 0x01}
	if _, err := DecompressArchive(corrupt); err == nil {
		t.Fatal("expected error for corrupt gzip payload")
	}
}
