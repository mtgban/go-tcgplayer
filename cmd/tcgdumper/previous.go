package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/mtgban/go-tcgplayer"
)

// previousIDs is the part of an earlier dump the shrink check reads
type previousIDs struct {
	Groups []struct {
		GroupID int `json:"groupId"`
	} `json:"groups"`
	Products []struct {
		ProductID int `json:"productId"`
	} `json:"products"`
}

// readPrevious returns the group and product ids of the dump at path
func readPrevious(path string) (groups, products map[int]bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	var prev previousIDs
	if err := json.NewDecoder(f).Decode(&prev); err != nil {
		return nil, nil, fmt.Errorf("reading the previous dump: %w", err)
	}
	groups = make(map[int]bool, len(prev.Groups))
	for _, g := range prev.Groups {
		groups[g.GroupID] = true
	}
	products = make(map[int]bool, len(prev.Products))
	for _, p := range prev.Products {
		products[p.ProductID] = true
	}
	if len(groups) == 0 || len(products) == 0 {
		return nil, nil, fmt.Errorf("the previous dump %s holds %d groups and %d products, nothing to compare with", path, len(groups), len(products))
	}
	return groups, products, nil
}

// change is how a set of ids moved from the previous dump to this one
type change struct {
	previous, current, added, removed int
}

func compare(previous map[int]bool, current []int) change {
	seen := make(map[int]bool, len(current))
	c := change{previous: len(previous)}
	for _, id := range current {
		if seen[id] {
			continue
		}
		seen[id] = true
		if !previous[id] {
			c.added++
		}
	}
	c.current = len(seen)
	for id := range previous {
		if !seen[id] {
			c.removed++
		}
	}
	return c
}

// check fails when more than maxShrink of the previous dump's ids are gone.
// It counts ids rather than totals, so products swapped for others cannot
// pass for a steady count.
func (c change) check(what string, maxShrink float64) error {
	if float64(c.removed) > maxShrink*float64(c.previous) {
		return fmt.Errorf("%d of the previous dump's %d %s are missing, more than the %.1f%% allowed: "+
			"rerun with -max-shrink 1 if the catalog really dropped them", c.removed, c.previous, what, maxShrink*100)
	}
	return nil
}

func groupIDs(groups []tcgplayer.Group) []int {
	out := make([]int, 0, len(groups))
	for _, g := range groups {
		out = append(out, g.GroupID)
	}
	return out
}

func productIDs(products []tcgplayer.Product) []int {
	out := make([]int, 0, len(products))
	for _, p := range products {
		out = append(out, p.ProductID)
	}
	return out
}

// writeSummary appends a markdown table of the dump's counts to path, which
// in the workflow is the job summary. compared is false when there was no
// previous dump, and only the current counts mean anything.
func writeSummary(path, category string, groups, products change, compared bool) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	table := fmt.Sprintf("### %s\n\n| | Groups | Products |\n|---|---|---|\n| This dump | %d | %d |\n",
		category, groups.current, products.current)
	if compared {
		table += fmt.Sprintf("| Previous dump | %d | %d |\n| Added | %d | %d |\n| Removed | %d | %d |\n",
			groups.previous, products.previous, groups.added, products.added, groups.removed, products.removed)
	} else {
		table += "\nNo previous dump to compare with.\n"
	}
	_, err = f.WriteString(table + "\n")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
