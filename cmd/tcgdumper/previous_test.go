package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writePrevious writes an earlier dump holding the given groups and products,
// as tcgdumper writes one, and returns its path.
func writePrevious(t *testing.T, groups, products []int) string {
	t.Helper()
	var g, p []string
	for _, id := range groups {
		g = append(g, fmt.Sprintf(`{"groupId": %d, "name": "Set %d"}`, id, id))
	}
	for _, id := range products {
		p = append(p, fmt.Sprintf(`{"productId": %d, "groupId": 10, "productType": "Cards"}`, id))
	}
	path := filepath.Join(t.TempDir(), "previous.json")
	doc := fmt.Sprintf(`{"category": {"categoryId": 1}, "groups": [%s], "products": [%s]}`, strings.Join(g, ","), strings.Join(p, ","))
	if err := os.WriteFile(path, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func ids(from, to int) []int {
	var out []int
	for i := from; i <= to; i++ {
		out = append(out, i)
	}
	return out
}

// The API can serve a fraction of the catalog with counts to match, which
// every check against its own counts passes. Losing a quarter of the products
// since the last dump is that, and nothing may be written.
func TestShrunkProductsFailTheDump(t *testing.T) {
	serveCatalog(t, map[string][]int{"Cards": {1, 2, 3}}, 3, 0)
	code, logged, _ := runDumperOutput(t, "-previous", writePrevious(t, []int{10}, ids(1, 4)))
	if code == 0 {
		t.Fatalf("exit = 0, want non-zero: product 4 is gone\n%s", logged)
	}
	if !strings.Contains(logged, "1 of the previous dump's 4 products are missing") {
		t.Errorf("stderr does not name the shrink:\n%s", logged)
	}
}

// A count can hold steady while the ids under it change, so the check counts
// ids that went missing, not the difference in totals.
func TestSwappedProductsFailTheDump(t *testing.T) {
	serveCatalog(t, map[string][]int{"Cards": {1, 2, 3, 5}}, 4, 0)
	code, logged, _ := runDumperOutput(t, "-previous", writePrevious(t, []int{10}, ids(1, 4)), "-max-shrink", "0.1")
	if code == 0 || !strings.Contains(logged, "1 of the previous dump's 4 products are missing") {
		t.Fatalf("exit %d, want the swap of 4 for 5 refused:\n%s", code, logged)
	}
}

func TestShrunkGroupsFailTheDump(t *testing.T) {
	serveCatalog(t, map[string][]int{"Cards": {1, 2, 3}}, 3, 0)
	code, logged, _ := runDumperOutput(t, "-previous", writePrevious(t, []int{10, 11}, ids(1, 3)))
	if code == 0 || !strings.Contains(logged, "1 of the previous dump's 2 groups are missing") {
		t.Fatalf("exit %d, want the lost group refused:\n%s", code, logged)
	}
}

// The catalog does drop products: Pokemon lost 32 of 33,136 one night in
// November 2026. A loss inside the allowance is written.
func TestShrinkWithinTheAllowancePasses(t *testing.T) {
	serveCatalog(t, map[string][]int{"Cards": ids(1, 199)}, 199, 0)
	code, logged, dump := runDumperOutput(t, "-previous", writePrevious(t, []int{10}, ids(1, 200)))
	if code != 0 || len(dump) == 0 {
		t.Fatalf("exit %d, want 1 of 200 products missing accepted:\n%s", code, logged)
	}
}

// -max-shrink 1 is how a run is told the catalog really dropped them.
func TestShrinkAllowedByHand(t *testing.T) {
	serveCatalog(t, map[string][]int{"Cards": {1, 2, 3}}, 3, 0)
	code, logged, _ := runDumperOutput(t, "-previous", writePrevious(t, []int{10, 11}, ids(1, 6)), "-max-shrink", "1")
	if code != 0 {
		t.Fatalf("exit %d, want the shrink allowed:\n%s", code, logged)
	}
}

func TestUnreadablePreviousFailsTheDump(t *testing.T) {
	serveCatalog(t, map[string][]int{"Cards": {1, 2, 3}}, 3, 0)
	empty := writePrevious(t, nil, nil)
	for _, path := range []string{filepath.Join(t.TempDir(), "missing.json"), empty} {
		if code, logged, _ := runDumperOutput(t, "-previous", path); code == 0 {
			t.Errorf("-previous %s: exit 0, want non-zero\n%s", path, logged)
		}
	}
}

func TestSummary(t *testing.T) {
	serveCatalog(t, map[string][]int{"Cards": {1, 2, 3}}, 3, 0)
	summary := filepath.Join(t.TempDir(), "summary.md")
	code, logged, _ := runDumperOutput(t, "-previous", writePrevious(t, []int{10}, []int{1, 2, 4}), "-max-shrink", "1", "-summary", summary)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, logged)
	}
	got, err := os.ReadFile(summary)
	if err != nil {
		t.Fatal(err)
	}
	want := "### Test\n\n| | Groups | Products |\n|---|---|---|\n| This dump | 1 | 3 |\n" +
		"| Previous dump | 1 | 3 |\n| Added | 0 | 1 |\n| Removed | 0 | 1 |\n\n"
	if string(got) != want {
		t.Errorf("summary =\n%s\nwant\n%s", got, want)
	}
}
