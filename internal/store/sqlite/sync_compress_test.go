package sqlite

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const botDownloadLimit = 20 << 20 // what getFile allows a bot to download

// fakeDBFile writes a file that starts like SQLite and is size bytes long.
// compressible selects repeated text (like real chat JSON) over random bytes.
func fakeDBFile(t *testing.T, size int, compressible bool) (string, []byte) {
	t.Helper()
	data := make([]byte, size)
	copy(data, "SQLite format 3\x00")
	if compressible {
		unit := []byte(`{"role":"assistant","content":"some typical chat message text"}` + "\n")
		for i := 16; i < size; i++ {
			data[i] = unit[i%len(unit)]
		}
	} else if _, err := rand.Read(data[16:]); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "awaki.db")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p, data
}

func syncerFor(path string, api TGAPI) *Syncer {
	return NewSyncer(&Store{path: path}, api, 1, time.Hour)
}

func sha(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// The reported incident: a database over 20 MB uploads fine but can never be
// downloaded again, so a restart on an empty disk lost everything.
func TestDatabaseOver20MBIsCompressedAndStillRestorable(t *testing.T) {
	path, raw := fakeDBFile(t, 21<<20, true)
	api := newFakeTG()
	api.maxDownload = botDownloadLimit

	syncerFor(path, api).flush(true)

	gz := api.doc("awaki-v1.db.gz")
	if gz == nil {
		t.Fatalf("a 21 MB snapshot must be uploaded compressed; calls: %v", api.callLog())
	}
	if len(gz) > botDownloadLimit/2 {
		t.Fatalf("compressed snapshot is %d bytes; it must stay far below the %d byte download limit", len(gz), botDownloadLimit)
	}
	var man Manifest
	if err := json.Unmarshal(api.doc("awaki-manifest.json"), &man); err != nil {
		t.Fatal(err)
	}
	if man.LatestHash != sha(raw) {
		t.Errorf("manifest hash must describe the RAW database so restore can verify it")
	}
	if man.LatestVer != 1 || man.History[0].Size != len(gz) {
		t.Errorf("manifest = %+v (size should be the uploaded %d bytes)", man.History[0], len(gz))
	}
	if !strings.Contains(api.caps[api.byName["awaki-v1.db.gz"]], "enc=gzip") {
		t.Error("caption should say enc=gzip")
	}

	dst := filepath.Join(t.TempDir(), "awaki.db")
	ok, err := BootstrapFromTelegram(context.Background(), api, 1, dst)
	if err != nil || !ok {
		t.Fatalf("restore failed: %v", err)
	}
	got, _ := os.ReadFile(dst)
	if !bytes.Equal(got, raw) {
		t.Fatal("restored database differs from the original")
	}
}

// Documents the failure mode itself: a raw snapshot over the limit cannot be
// restored, and the caller can tell that apart from "nothing stored yet".
func TestOversizedLegacySnapshotFailsLoudlyNotAsFirstInstall(t *testing.T) {
	_, raw := fakeDBFile(t, 21<<20, true)
	api := newFakeTG()
	api.maxDownload = botDownloadLimit
	ctx := context.Background()
	msg, fid, err := api.SendDocument(ctx, 1, "awaki-v353.db", raw, "awaki:db;ver=353")
	if err != nil {
		t.Fatal(err)
	}
	man, _ := json.Marshal(Manifest{LatestVer: 353, LatestFileID: fid, LatestMsgID: msg, LatestHash: sha(raw),
		History: []ManifestEntry{{Ver: 353, FileID: fid, MsgID: msg, Hash: sha(raw), Size: len(raw)}}})
	mmsg, _, _ := api.SendDocument(ctx, 1, "awaki-manifest.json", man, "awaki:dbmanifest;ver=353")
	_ = api.PinMessage(ctx, 1, mmsg)

	ok, err := BootstrapFromTelegram(ctx, api, 1, filepath.Join(t.TempDir(), "awaki.db"))
	if ok || err == nil {
		t.Fatalf("restore of an over-limit snapshot cannot succeed here: ok=%v err=%v", ok, err)
	}
	if IsNoSnapshot(err) {
		t.Fatalf("an existing-but-unrestorable snapshot must NOT look like a first install (that is what let a fresh DB replace the backup): %v", err)
	}
}

func TestNothingPinnedIsTheFirstInstallCase(t *testing.T) {
	_, err := BootstrapFromTelegram(context.Background(), newFakeTG(), 1, filepath.Join(t.TempDir(), "awaki.db"))
	if !IsNoSnapshot(err) {
		t.Fatalf("empty chat should be ErrNoSnapshot, got %v", err)
	}
	// a transient failure must not be mistaken for it
	api := &errPinTG{fakeTG: newFakeTG()}
	if _, err := BootstrapFromTelegram(context.Background(), api, 1, filepath.Join(t.TempDir(), "awaki.db")); IsNoSnapshot(err) || err == nil {
		t.Fatalf("a network error is not 'no snapshot': %v", err)
	}
}

type errPinTG struct{ *fakeTG }

func (e *errPinTG) GetChatPinnedFile(context.Context, int64) (string, string, int, error) {
	return "", "", 0, context.DeadlineExceeded
}

func TestSmallDatabasesStayUncompressed(t *testing.T) {
	path, raw := fakeDBFile(t, 1<<20, true)
	api := newFakeTG()
	syncerFor(path, api).flush(true)
	if got := api.doc("awaki-v1.db"); !bytes.Equal(got, raw) {
		t.Fatalf("small snapshots keep the plain format; calls: %v", api.callLog())
	}
	if api.doc("awaki-v1.db.gz") != nil {
		t.Error("small snapshot must not be compressed")
	}
}

// Never claim a backup that could not be restored.
func TestSnapshotThatCouldNeverBeRestoredIsNotUploaded(t *testing.T) {
	path, _ := fakeDBFile(t, 25<<20, false) // random: incompressible
	api := newFakeTG()
	syncerFor(path, api).flush(true)
	for _, c := range api.callLog() {
		if strings.HasPrefix(c, "send") || strings.HasPrefix(c, "pin") {
			t.Fatalf("an unrestorable snapshot was uploaded or pinned: %v", api.callLog())
		}
	}
}

// The recovery path for the old 21 MB database: gzip it, upload it to the
// storage chat with an awaki:db caption, pin it, restart.
func TestPinnedGzipDatabaseRestoresAndContinuesVersions(t *testing.T) {
	_, raw := fakeDBFile(t, 21<<20, true)
	gz, err := gzipBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	api := newFakeTG()
	api.maxDownload = botDownloadLimit
	ctx := context.Background()
	msg, _, err := api.SendDocument(ctx, 1, "awaki-v353.db.gz", gz, "awaki:db;ver=353;enc=gzip")
	if err != nil {
		t.Fatal(err)
	}
	_ = api.PinMessage(ctx, 1, msg)

	dst := filepath.Join(t.TempDir(), "awaki.db")
	if ok, err := BootstrapFromTelegram(ctx, api, 1, dst); err != nil || !ok {
		t.Fatalf("restore: ok=%v err=%v", ok, err)
	}
	if got, _ := os.ReadFile(dst); !bytes.Equal(got, raw) {
		t.Fatal("restored bytes differ")
	}
	// next snapshot continues at v354 (taken from the caption), not v1
	sy := syncerFor(dst, api)
	sy.SeedFromTelegram(ctx)
	os.WriteFile(dst, append(raw[:len(raw)-1:len(raw)-1], 'Z'), 0o600) // change something
	sy.flush(true)
	if api.doc("awaki-v354.db.gz") == nil {
		t.Fatalf("version counter should continue from the caption; calls: %v", api.callLog())
	}
}

// After a restart the history must continue; before the fix every restart
// began again at v1 and the pinned manifest forgot its rollback chain.
func TestVersionsAndHistoryContinueAcrossRestarts(t *testing.T) {
	path, raw := fakeDBFile(t, 64<<10, true)
	api := newFakeTG()
	ctx := context.Background()

	syncerFor(path, api).flush(true) // process 1: v1
	os.WriteFile(path, append(raw[:len(raw)-1:len(raw)-1], 'A'), 0o600)
	s2 := syncerFor(path, api) // restart: a brand new Syncer
	s2.SeedFromTelegram(ctx)
	s2.flush(true)

	var man Manifest
	_, fid, _, _ := api.GetChatPinnedFile(ctx, 1)
	data, _ := api.DownloadFile(ctx, fid)
	if err := json.Unmarshal(data, &man); err != nil {
		t.Fatalf("pinned document is not a manifest: %v", err)
	}
	if man.LatestVer != 2 || len(man.History) != 2 {
		t.Fatalf("after a restart the manifest must continue: ver=%d history=%d", man.LatestVer, len(man.History))
	}
	if api.doc("awaki-v2.db") == nil {
		t.Errorf("second process should have written v2, calls: %v", api.callLog())
	}
}

func TestSeedingIsHarmlessWhenNothingIsPinnedOrDownloadFails(t *testing.T) {
	path, _ := fakeDBFile(t, 64<<10, true)
	s := syncerFor(path, newFakeTG())
	s.SeedFromTelegram(context.Background()) // nothing pinned: must not panic or invent a version
	if s.manifest.LatestVer != 0 {
		t.Fatalf("ver = %d", s.manifest.LatestVer)
	}
	api := newFakeTG()
	ctx := context.Background()
	msg, fid, _ := api.SendDocument(ctx, 1, "awaki-manifest.json", []byte("{}"), "awaki:dbmanifest;ver=7")
	_ = api.PinMessage(ctx, 1, msg)
	api.failDownload = fid
	s2 := syncerFor(path, api)
	s2.SeedFromTelegram(ctx)
	if s2.manifest.LatestVer != 7 { // the caption alone is enough to continue the counter
		t.Fatalf("ver = %d, want 7 from the caption", s2.manifest.LatestVer)
	}
}

func TestDecodeSnapshot(t *testing.T) {
	plain := []byte("SQLite format 3\x00 body")
	if got, err := decodeSnapshot(plain); err != nil || !bytes.Equal(got, plain) {
		t.Fatal("plain databases must pass through untouched")
	}
	gz, _ := gzipBytes(plain)
	if got, err := decodeSnapshot(gz); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("round trip: %v", err)
	}
	if _, err := decodeSnapshot(gz[:len(gz)-6]); err == nil {
		t.Fatal("truncated gzip must be rejected, not half-restored")
	}
	if _, err := decodeSnapshot([]byte{0x1f, 0x8b, 0, 0}); err == nil {
		t.Fatal("garbage after the gzip magic must be rejected")
	}
	if got, err := decodeSnapshot(nil); err != nil || got != nil {
		t.Fatal("empty input is passed through (callers reject it as not-sqlite)")
	}
}

func TestCorruptCompressedSnapshotFallsBackToOlderHistory(t *testing.T) {
	_, raw := fakeDBFile(t, 64<<10, true)
	api := newFakeTG()
	ctx := context.Background()
	okMsg, okID, _ := api.SendDocument(ctx, 1, "awaki-v1.db", raw, "awaki:db;ver=1")
	gz, _ := gzipBytes(raw)
	badMsg, badID, _ := api.SendDocument(ctx, 1, "awaki-v2.db.gz", gz[:len(gz)/2], "awaki:db;ver=2;enc=gzip")
	man, _ := json.Marshal(Manifest{LatestVer: 2, LatestFileID: badID, LatestMsgID: badMsg, LatestHash: sha(raw),
		History: []ManifestEntry{{Ver: 2, FileID: badID, Hash: sha(raw)}, {Ver: 1, FileID: okID, MsgID: okMsg, Hash: sha(raw)}}})
	mmsg, _, _ := api.SendDocument(ctx, 1, "awaki-manifest.json", man, "awaki:dbmanifest;ver=2")
	_ = api.PinMessage(ctx, 1, mmsg)
	dst := filepath.Join(t.TempDir(), "awaki.db")
	if ok, err := BootstrapFromTelegram(ctx, api, 1, dst); err != nil || !ok {
		t.Fatalf("should fall back to v1: %v", err)
	}
	if got, _ := os.ReadFile(dst); !bytes.Equal(got, raw) {
		t.Fatal("wrong snapshot restored")
	}
}
