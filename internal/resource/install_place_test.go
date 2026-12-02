package resource

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

/**
 * The names these tests guard are the names ComfyUI and the resource centre read.
 *
 * A model file at `models/…/x.safetensors` and a directory at `custom_nodes/<name>` are each the whole
 * install record: `installNodeLike` skips a directory that exists, and the status layer reports a resource
 * present because the path is there. So a thing that arrived half-way is worse than a thing that did not
 * arrive — it is claimed as installed, and the next install skips it. Both `copyFile` and `installDir`
 * therefore land their bytes under a staging name and rename them into place, and delete the staging name
 * when the copy stops.
 */

func TestInstallDirPublishesUnderOneName(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "payload", "comfyui-example")
	if err := os.MkdirAll(filepath.Join(source, "web"), 0o755); err != nil {
		t.Fatalf("prepare source: %v", err)
	}
	if err := os.WriteFile(filepath.Join(source, "__init__.py"), []byte("print(1)\n"), 0o644); err != nil {
		t.Fatalf("prepare source file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(source, "web", "panel.js"), []byte("console.log(1)\n"), 0o644); err != nil {
		t.Fatalf("prepare nested file: %v", err)
	}

	destination := filepath.Join(dir, "custom_nodes", "comfyui-example")
	written, err := installDir(context.Background(), source, destination)
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if written == 0 {
		t.Errorf("installDir reported no bytes for a directory with two files")
	}
	for _, want := range []string{"__init__.py", "web/panel.js"} {
		if _, err := os.Stat(filepath.Join(destination, filepath.FromSlash(want))); err != nil {
			t.Errorf("%s missing after install: %v", want, err)
		}
	}
	if _, err := os.Stat(destination + installingSuffix); !os.IsNotExist(err) {
		t.Errorf("the staging directory survived the publish: err=%v", err)
	}
}

func TestInstallDirLeavesNothingWhenTheCopyFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("an unreadable file is readable to root, and the failure this test needs cannot be made")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "payload", "comfyui-example")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatalf("prepare source: %v", err)
	}
	// Walking is lexical, so the copy reaches the second entry with the first already written: the
	// half-copied directory exists somewhere when the failure happens.
	if err := os.WriteFile(filepath.Join(source, "a-first.py"), []byte("print(1)\n"), 0o644); err != nil {
		t.Fatalf("prepare the copyable file: %v", err)
	}
	unreadable := filepath.Join(source, "z-last.py")
	if err := os.WriteFile(unreadable, []byte("print(2)\n"), 0o000); err != nil {
		t.Fatalf("prepare the unreadable file: %v", err)
	}

	destination := filepath.Join(dir, "custom_nodes", "comfyui-example")
	if _, err := installDir(context.Background(), source, destination); err == nil {
		t.Fatal("an unreadable file copied without an error")
	} else if !strings.Contains(err.Error(), "z-last.py") {
		t.Errorf("the failure does not name the file it stopped on: %v", err)
	}
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Errorf("a half-copied directory carries the name that means installed: err=%v", err)
	}
	if _, err := os.Stat(destination + installingSuffix); !os.IsNotExist(err) {
		t.Errorf("the staging directory was left behind for the next install to trip over: err=%v", err)
	}
}

func TestInstallDirReplacesAStagingDirectoryLeftBehind(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "payload", "comfyui-example")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatalf("prepare source: %v", err)
	}
	if err := os.WriteFile(filepath.Join(source, "fresh.py"), []byte("print(1)\n"), 0o644); err != nil {
		t.Fatalf("prepare source file: %v", err)
	}

	// A process killed mid-copy leaves a staging directory. Installing again must produce the new pack
	// alone, not the old half merged into it.
	staging := filepath.Join(dir, "custom_nodes", "comfyui-example") + installingSuffix
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatalf("prepare stale staging: %v", err)
	}
	if err := os.WriteFile(filepath.Join(staging, "stale.py"), []byte("print(0)\n"), 0o644); err != nil {
		t.Fatalf("prepare stale file: %v", err)
	}

	destination := filepath.Join(dir, "custom_nodes", "comfyui-example")
	if _, err := installDir(context.Background(), source, destination); err != nil {
		t.Fatalf("install: %v", err)
	}
	if _, err := os.Stat(filepath.Join(destination, "fresh.py")); err != nil {
		t.Errorf("fresh.py missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(destination, "stale.py")); !os.IsNotExist(err) {
		t.Errorf("a file from an older attempt is in the installed directory: err=%v", err)
	}
}

func TestCopyFileLeavesNoTruncatedFile(t *testing.T) {
	dir := t.TempDir()
	// A directory as the source: opening it succeeds and reading it fails, which is the same shape as a
	// disk that fills part-way through a copy.
	if _, err := copyFile(context.Background(), dir, filepath.Join(dir, "models", "diffusion_models", "clip.safetensors")); err == nil {
		t.Fatal("reading a directory as a file succeeded")
	}
	target := filepath.Join(dir, "models", "diffusion_models", "clip.safetensors")
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Errorf("a failed copy left a file at the path ComfyUI will load: err=%v", err)
	}
	if _, err := os.Stat(target + ".part"); !os.IsNotExist(err) {
		t.Errorf("the staged file was left behind: err=%v", err)
	}
}
