package project

import (
	"bytes"
	"compress/gzip"
	"io"
)

// This file implements the wire format for project archives in cloud storage
// (Telegram documents). Zips are compressed per-entry with Deflate, but git
// object databases, images and other already-dense payloads inside the zip
// leave 10–30 % on the table plus zip container overhead. An outer gzip of
// the whole zip typically shrinks archives further at negligible CPU cost,
// which directly reduces upload/download time on the storage channel.
//
// Format: gzip magic (0x1f 0x8b) prefix = compressed; anything else = a
// legacy plain zip, passed through unchanged. No caption/manifest flag is
// needed, so compressed and legacy archives interoperate freely.

// gzipOverBytes is the archive size at which outer compression pays off.
// Below ~1 MB the transfer is fast anyway and CPU is better spent elsewhere.
const gzipOverBytes = 1 << 20

// CompressArchive wraps zip bytes in gzip when the payload is large enough
// for it to matter. Returns the possibly-wrapped bytes.
func CompressArchive(zip []byte) []byte {
	if len(zip) < gzipOverBytes || isGzipped(zip) {
		return zip
	}
	var buf bytes.Buffer
	buf.Grow(len(zip) / 2)
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	if err != nil {
		return zip // unreachable with a constant level; keep the plain zip
	}
	if _, err := zw.Write(zip); err != nil {
		return zip
	}
	if err := zw.Close(); err != nil {
		return zip
	}
	// Pathological case: gzip made it bigger (incompressible payload plus
	// framing). Ship the plain zip instead.
	if buf.Len() >= len(zip) {
		return zip
	}
	return buf.Bytes()
}

// DecompressArchive reverses CompressArchive: gzip payloads are unwrapped,
// plain zips pass through unchanged (so every archive written before
// compression existed still restores).
func DecompressArchive(data []byte) ([]byte, error) {
	if !isGzipped(data) {
		return data, nil
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	out, err := io.ReadAll(io.LimitReader(zr, maxDecompressedArchive+1))
	if err != nil {
		return nil, err
	}
	if len(out) > maxDecompressedArchive {
		return nil, io.ErrUnexpectedEOF // decompressed beyond any sane archive size
	}
	return out, nil
}

func isGzipped(b []byte) bool {
	return len(b) >= 2 && b[0] == 0x1f && b[1] == 0x8b
}

// maxDecompressedArchive is a sanity cap: a corrupt or hostile archive must
// not be able to expand into unbounded memory during restore.
const maxDecompressedArchive = 1 << 30 // 1 GiB
