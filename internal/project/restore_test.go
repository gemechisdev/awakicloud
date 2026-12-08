package project

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/gemechischala/awaki/internal/workspace"
)

type brokenBlobs struct {
	*memBlobs
	broken bool
}

func (b *brokenBlobs) LoadArchive(ctx context.Context, slug string) (Meta, []byte, error) {
	if b.broken {
		return Meta{}, nil, errors.New("download failed")
	}
	return b.memBlobs.LoadArchive(ctx, slug)
}

func TestRestoreFailureNeverEmptiesProject(t *testing.T) {
	ctx := context.Background()
	blobs := &brokenBlobs{memBlobs: newMemBlobs()}
	m := NewManager(t.TempDir(), blobs)
	if _, err := m.Create("demo", "c1"); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(m.ProjectDir("demo"), "main.go")
	if err := os.WriteFile(file, []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Sync(ctx, "demo"); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(m.ProjectDir("demo")); err != nil {
		t.Fatal(err)
	}

	blobs.broken = true
	before := workspace.Root()
	if err := m.ActivateProject(ctx, "demo"); err == nil {
		t.Fatal("want error when the archive cannot be loaded")
	}
	if workspace.Root() != before {
		t.Fatal("workspace moved despite failed restore")
	}
	if err := os.MkdirAll(m.ProjectDir("demo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.SyncIfTreeChanged(ctx, "demo"); err == nil {
		t.Fatal("empty tree was synced over an unreadable archive")
	}

	// Marker present, tree empty, local-only file: must restore and keep .env.
	blobs.broken = false
	if err := m.writeMeta(Meta{Slug: "demo", Name: "demo"}); err != nil {
		t.Fatal(err)
	}
	env := filepath.Join(m.ProjectDir("demo"), ".env")
	if err := os.WriteFile(env, []byte("A=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.ActivateProject(ctx, "demo"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{file, env} {
		if _, err := os.Stat(p); err != nil {
			t.Fatal(err)
		}
	}
}
