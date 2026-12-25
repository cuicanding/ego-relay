package connector

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveFilePath(t *testing.T) {
	root := t.TempDir()
	inside := filepath.Join(root, "shots", "one.png")
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "relative", input: "shots/one.png", want: inside},
		{name: "absolute inside", input: inside, want: inside},
		{name: "parent escape", input: "../outside.txt", wantErr: true},
		{name: "absolute outside", input: filepath.Join(filepath.Dir(root), "outside.txt"), wantErr: true},
		{name: "root itself", input: ".", wantErr: true},
		{name: "empty", input: "", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveFilePath(root, tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("resolveFilePath(%q) = %q, want error", tc.input, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveFilePath(%q): %v", tc.input, err)
			}
			if got != tc.want {
				t.Fatalf("resolveFilePath(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestReplaceFileOverwrites(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.txt")
	temp := filepath.Join(dir, "temp.txt")
	if err := os.WriteFile(target, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(temp, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := replaceFile(temp, target); err != nil {
		t.Fatalf("replaceFile: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "new" {
		t.Fatalf("target = %q, want new", got)
	}
	if _, err := os.Stat(temp); !os.IsNotExist(err) {
		t.Fatalf("temp still exists: %v", err)
	}
}
