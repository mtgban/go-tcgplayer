package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// dispatchOptions reads the category menu out of catalog-dump.yml: the items
// of the one options: list in the file.
func dispatchOptions(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile("../../.github/workflows/catalog-dump.yml")
	if err != nil {
		t.Fatal(err)
	}
	var options []string
	inOptions := false
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		switch {
		case line == "options:":
			inOptions = true
		case inOptions && strings.HasPrefix(line, "- "):
			options = append(options, strings.TrimPrefix(line, "- "))
		case inOptions:
			return options
		}
	}
	t.Fatal("catalog-dump.yml has no options: list")
	return nil
}

// The dispatch menu cannot be built from nightly, since GitHub reads choice
// options from the file itself, so it repeats the names; a category added to
// one and not the other would be undumpable by hand, or offered and refused.
func TestDispatchMenuNamesTheNightlyCategories(t *testing.T) {
	want := []string{"all"}
	for _, c := range nightly {
		want = append(want, c.Name)
	}
	if got := dispatchOptions(t); !slices.Equal(got, want) {
		t.Errorf("catalog-dump.yml options = %q, want %q", got, want)
	}
}

// The workflow builds its matrix from this output, reading name and category.
func TestNightlyPrintsTheMatrix(t *testing.T) {
	code, logged, out := runDumperOutput(t, "-nightly")
	if code != 0 {
		t.Fatalf("exit = %d, want 0\n%s", code, logged)
	}
	var got []map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("decoding %s: %v", out, err)
	}
	if len(got) != len(nightly) {
		t.Fatalf("printed %d categories, want %d: %s", len(got), len(nightly), out)
	}
	for i, c := range nightly {
		if got[i]["name"] != c.Name || got[i]["category"] != float64(c.Category) {
			t.Errorf("entry %d = %v, want name %q category %d", i, got[i], c.Name, c.Category)
		}
	}
}
