package project

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestDeleteRemovesArchiveAndTree(t *testing.T) {
	ctx := context.Background()
	blobs := newMemBlobs()
	m := NewManager(t.TempDir(), blobs)
	if _, err := m.Create("demo", "chat1"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.ProjectDir("demo"), "a.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Sync(ctx, "demo", "chat1"); err != nil {
		t.Fatal(err)
	}
	if _, ok := blobs.meta["demo"]; !ok {
		t.Fatal("precondition: archive should exist after sync")
	}

	if err := m.Delete(ctx, "demo"); err != nil {
		t.Fatal(err)
	}
	if _, ok := blobs.meta["demo"]; ok {
		t.Error("archive survived delete")
	}
	if _, err := os.Stat(m.ProjectDir("demo")); !os.IsNotExist(err) {
		t.Errorf("project dir survived delete: %v", err)
	}
}

func TestDeleteRejectsUnsafeSlugs(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(dir, nil)
	for _, slug := range []string{"", ".", "..", "../x", "a/b"} {
		if err := m.Delete(context.Background(), slug); err == nil {
			t.Errorf("slug %q should be rejected", slug)
		}
	}
}

func TestLocalBlobStoreDeleteArchive(t *testing.T) {
	ctx := context.Background()
	s := NewLocalBlobStore(t.TempDir())
	if err := s.SaveArchive(ctx, Meta{Slug: "demo", Name: "Demo"}, []byte("zip")); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteArchive(ctx, "demo"); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.ListArchives(ctx); len(list) != 0 {
		t.Fatalf("archive still listed: %+v", list)
	}
	if err := s.DeleteArchive(ctx, "demo"); err != nil {
		t.Fatalf("second delete must be a no-op, got %v", err)
	}
}
