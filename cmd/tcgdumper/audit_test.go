package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/mtgban/go-tcgplayer"
)

// serveAudit stands in for the API across every category. platform is how
// many categories it lists, byType the products each category files under each
// type, and total each category's unfiltered count; anything left out is 0.
func serveAudit(t *testing.T, platform int, byType map[int]map[string]int, total map[int]int) {
	t.Helper()
	envelope := func(w http.ResponseWriter, n int, results string) {
		fmt.Fprintf(w, `{"totalItems": %d, "success": true, "errors": [], "results": %s}`, n, results)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"access_token": "t", "token_type": "bearer", "expires_in": 86400}`)
	})
	mux.HandleFunc("/catalog/categories", func(w http.ResponseWriter, r *http.Request) {
		envelope(w, platform, `[]`)
	})
	mux.HandleFunc("/catalog/categories/", func(w http.ResponseWriter, r *http.Request) {
		var found []string
		for _, field := range strings.Split(strings.TrimPrefix(r.URL.Path, "/catalog/categories/"), ",") {
			id, _ := strconv.Atoi(field)
			if id >= 1 && id <= platform {
				found = append(found, fmt.Sprintf(`{"categoryId": %d, "name": "Game %d"}`, id, id))
			}
		}
		if len(found) == 0 {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"totalItems": 0, "success": false, "errors": ["No categories found."], "results": []}`)
			return
		}
		envelope(w, len(found), "["+strings.Join(found, ",")+"]")
	})
	mux.HandleFunc("/catalog/products", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		id, _ := strconv.Atoi(q.Get("categoryId"))
		if q.Get("productTypes") == "" {
			envelope(w, total[id], `[]`)
			return
		}
		envelope(w, byType[id][q.Get("productTypes")], `[]`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	token, categories, products := tcgplayer.TokenURL, tcgplayer.CatalogCategoriesURL, tcgplayer.CatalogProductsURL
	t.Cleanup(func() {
		tcgplayer.TokenURL, tcgplayer.CatalogCategoriesURL, tcgplayer.CatalogProductsURL = token, categories, products
	})
	tcgplayer.TokenURL = srv.URL + "/token"
	tcgplayer.CatalogCategoriesURL = srv.URL + "/catalog/categories"
	tcgplayer.CatalogProductsURL = srv.URL + "/catalog/products"
}

func known() int { return len(tcgplayer.Categories()) }

func TestAuditPasses(t *testing.T) {
	serveAudit(t, known(),
		map[int]map[string]int{tcgplayer.CategoryPokemon: {"Cards": 7, "Sealed Products": 3}},
		map[int]int{tcgplayer.CategoryPokemon: 10, tcgplayer.CategoryBoardgames: 5})
	summary := filepath.Join(t.TempDir(), "summary.md")
	code, logged, _ := runDumperOutput(t, "-audit", "-summary", summary)
	if code != 0 {
		t.Fatalf("exit = %d, want 0\n%s", code, logged)
	}
	report, err := os.ReadFile(summary)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []string{
		fmt.Sprintf("| %d | Game %d | 10 | 10 | ok |", tcgplayer.CategoryPokemon, tcgplayer.CategoryPokemon),
		fmt.Sprintf("| %d | Game %d | 5 | – | no product types named |", tcgplayer.CategoryBoardgames, tcgplayer.CategoryBoardgames),
	} {
		if !strings.Contains(string(report), row) {
			t.Errorf("report lacks %q:\n%s", row, report)
		}
	}
}

// The failure a stale table produces: a category files products under a
// type its entry does not name, which a dump of that category would miss.
func TestAuditFindsAnUnnamedType(t *testing.T) {
	serveAudit(t, known(),
		map[int]map[string]int{tcgplayer.CategoryPokemon: {"Cards": 7}},
		map[int]int{tcgplayer.CategoryPokemon: 10})
	code, logged, _ := runDumperOutput(t, "-audit")
	want := fmt.Sprintf("category %d (Game %d): its product types account for 7 of 10 products", tcgplayer.CategoryPokemon, tcgplayer.CategoryPokemon)
	if code == 0 || !strings.Contains(logged, want) {
		t.Fatalf("exit %d, want the shortfall reported as %q:\n%s", code, want, logged)
	}
}

// The other: the platform adds a category the package has no constant for.
func TestAuditFindsANewCategory(t *testing.T) {
	serveAudit(t, known()+2, nil, nil)
	code, logged, _ := runDumperOutput(t, "-audit")
	want := fmt.Sprintf("the platform lists %d categories and the package knows %d: %d Game %d, %d Game %d",
		known()+2, known(), known()+1, known()+1, known()+2, known()+2)
	if code == 0 || !strings.Contains(logged, want) {
		t.Fatalf("exit %d, want %q:\n%s", code, want, logged)
	}
}
