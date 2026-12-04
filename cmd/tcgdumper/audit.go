package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/mtgban/go-tcgplayer"
)

// probeAhead is how many ids past the last known category the audit asks the
// platform about. Categories arrive one or two at a time.
const probeAhead = 10

// audit checks the package's tables against the live catalog: that the
// platform lists no category past the last the package names, and that each
// category's product types account for its whole unfiltered count. Only the
// nightly categories are otherwise checked, by the dumps themselves. It logs
// every finding, appends a markdown report to summary when one is given, and
// returns the exit code.
func audit(ctx context.Context, tcg *tcgplayer.Client, log io.Writer, summary string) int {
	var failures []string
	var report strings.Builder
	fmt.Fprint(&report, "### Catalog audit\n\n")

	known := tcgplayer.Categories()
	platform, err := tcg.TotalCategories(ctx)
	if err != nil {
		fmt.Fprintln(log, "counting categories:", err)
		return 1
	}
	if platform > len(known) {
		failure := fmt.Sprintf("the platform lists %d categories and the package knows %d", platform, len(known))
		// Naming them is a courtesy; the count is the check
		probe := make([]int, probeAhead)
		for i := range probe {
			probe[i] = known[len(known)-1] + 1 + i
		}
		if unknown, err := categoryDetails(ctx, tcg, probe); err == nil && len(unknown) > 0 {
			var named []string
			for _, c := range unknown {
				named = append(named, fmt.Sprintf("%d %s", c.CategoryID, c.Name))
			}
			failure += ": " + strings.Join(named, ", ")
		}
		failures = append(failures, failure)
	}

	details, err := categoryDetails(ctx, tcg, known)
	if err != nil {
		fmt.Fprintln(log, "reading the known categories:", err)
		return 1
	}
	names := map[int]string{}
	for _, c := range details {
		names[c.CategoryID] = c.Name
	}

	fmt.Fprint(&report, "| Id | Category | Products | Named by its types | |\n|---|---|---|---|---|\n")
	all := tcgplayer.AllProductTypes()
	for _, id := range known {
		total, err := tcg.TotalProducts(ctx, id, nil)
		if err != nil {
			fmt.Fprintf(log, "counting category %d: %v\n", id, err)
			return 1
		}
		types := tcgplayer.ProductTypes(id)
		// ProductTypes answers every name for a category the table leaves
		// out, and no category in the table files under all of them
		if slices.Equal(types, all) {
			if total > 0 {
				fmt.Fprintf(&report, "| %d | %s | %d | – | no product types named |\n", id, names[id], total)
			}
			continue
		}
		named := 0
		var empty []string
		for _, productType := range types {
			n, err := tcg.TotalProducts(ctx, id, []string{productType})
			if err != nil {
				fmt.Fprintf(log, "counting category %d %s: %v\n", id, productType, err)
				return 1
			}
			if n == 0 {
				empty = append(empty, productType)
			}
			named += n
		}
		verdict := "ok"
		switch {
		case named < total:
			verdict = fmt.Sprintf("**%d products under a type not named**", total-named)
			failures = append(failures, fmt.Sprintf("category %d (%s): its product types account for %d of %d products", id, names[id], named, total))
		case named > total:
			verdict = "some products carry two types"
		}
		if len(empty) > 0 {
			verdict += fmt.Sprintf("; nothing under %s", strings.Join(empty, ", "))
		}
		fmt.Fprintf(&report, "| %d | %s | %d | %d | %s |\n", id, names[id], total, named, verdict)
	}

	if len(failures) > 0 {
		fmt.Fprint(&report, "\n**Failures**\n\n")
		for _, f := range failures {
			fmt.Fprintln(log, f)
			fmt.Fprint(&report, "- "+f+"\n")
		}
	}
	if summary != "" {
		f, err := os.OpenFile(summary, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			fmt.Fprintln(log, err)
			return 1
		}
		_, err = f.WriteString(report.String() + "\n")
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			fmt.Fprintln(log, err)
			return 1
		}
	}
	if len(failures) > 0 {
		return 1
	}
	fmt.Fprintln(log, "Audited", len(known), "categories: every table entry accounts for its category")
	return 0
}

// categoryDetails returns the details of whichever of ids the platform
// serves, reading a not-found as none of them
func categoryDetails(ctx context.Context, tcg *tcgplayer.Client, ids []int) ([]tcgplayer.Category, error) {
	var out []tcgplayer.Category
	for chunk := range slices.Chunk(ids, tcgplayer.MaxIDsInRequest) {
		got, err := tcg.GetCategoriesDetails(ctx, chunk)
		var apiErr *tcgplayer.APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, got...)
	}
	return out, nil
}
