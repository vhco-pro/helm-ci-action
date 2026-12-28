package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testOptions(t *testing.T) options {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	return options{
		workspace: root, temporary: t.TempDir(), chart: "testdata/tiny",
		version: "1.2.3", appVersion: "6.7.8",
	}
}

func TestChecksTheVersionedArchive(t *testing.T) {
	cfg := testOptions(t)
	output, err := check(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(output.archive) != "tiny-1.2.3.tgz" {
		t.Fatalf("unexpected archive %q", output.archive)
	}
	data, err := os.ReadFile(filepath.Join(output.bundle, "manifest.yaml"))
	if err != nil || !bytes.Contains(data, []byte(`app-version: "6.7.8"`)) {
		t.Fatalf("expected the versioned archive's rendered appVersion: %v\n%s", err, data)
	}
	again, err := check(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if output.sum != again.sum {
		t.Fatalf("same chart and values produced different archives: %s vs %s", output.sum, again.sum)
	}
}

func TestRejectsPathsOutsideCheckout(t *testing.T) {
	cfg := testOptions(t)
	cfg.chart = cfg.temporary
	if _, err := check(t.Context(), cfg); err == nil || !strings.Contains(err.Error(), "workspace") {
		t.Fatalf("expected a workspace boundary error, got %v", err)
	}
}

func TestRejectsDuplicateYamlKeys(t *testing.T) {
	err := verifyRender([]byte("apiVersion: v1\nkind: ConfigMap\nkind: Secret\n"))
	if err == nil {
		t.Fatal("duplicate key passed")
	}
}
