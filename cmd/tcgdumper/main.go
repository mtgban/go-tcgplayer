// Command tcgdumper writes a category's whole TCGplayer catalog as one
// json document: its groups, its products with their skus, and the
// metadata naming the ids those skus carry.
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/mtgban/go-tcgplayer"
)

// run dumps the category its args name to stdout, logging to stderr, and
// returns the exit code
func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("tcgdumper", flag.ContinueOnError)
	flags.SetOutput(stderr)
	categoryOpt := flags.Int("category", 0, "category id to dump")
	tcgPublicKeyOpt := flags.String("pub", "", "TCGplayer public key")
	tcgPrivateKeyOpt := flags.String("pri", "", "TCGplayer private key")
	threadOpt := flags.Int("thread", 8, "How many threads to spawn")
	var prettyOpt bool
	flags.BoolVar(&prettyOpt, "pretty", false, "indent the JSON output")
	flags.BoolVar(&prettyOpt, "p", false, "indent the JSON output (shorthand)")
	nightlyOpt := flags.Bool("nightly", false, "print the categories dumped nightly, as the workflow matrix, and exit")
	previousOpt := flags.String("previous", "", "an earlier dump of the category, to refuse a dump that lost more than -max-shrink of its products or groups")
	maxShrinkOpt := flags.Float64("max-shrink", 0.01, "the fraction of the previous dump's products, and of its groups, allowed to be missing")
	auditOpt := flags.Bool("audit", false, "check every category's product types against the live catalog instead of dumping one")
	summaryOpt := flags.String("summary", "", "a file to append a markdown report to: the dump's counts, or with -audit its findings")
	if err := flags.Parse(args); err != nil {
		// -h has printed the usage it asked for
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	ctx := context.Background()

	if *nightlyOpt {
		if err := json.NewEncoder(stdout).Encode(nightly); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}

	pubKey, priKey := *tcgPublicKeyOpt, *tcgPrivateKeyOpt
	if pubKey == "" {
		pubKey = os.Getenv("TCGPLAYER_PUBLIC_KEY")
	}
	if priKey == "" {
		priKey = os.Getenv("TCGPLAYER_PRIVATE_KEY")
	}

	if *threadOpt < 1 {
		fmt.Fprintln(stderr, "thread must be positive")
		return 1
	}

	// Each retried failure goes to the log, so a slow night shows whether the
	// API was throttling it
	logger := slog.New(slog.NewTextHandler(stderr, nil))

	if *auditOpt {
		tcgClient, err := tcgplayer.NewClient(pubKey, priKey, tcgplayer.WithLogger(logger))
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return audit(ctx, tcgClient, stderr, *summaryOpt)
	}

	if *categoryOpt == 0 {
		fmt.Fprintln(stderr, "Missing category id")
		return 1
	}

	var previousGroups, previousProducts map[int]bool
	if *previousOpt != "" {
		var err error
		previousGroups, previousProducts, err = readPrevious(*previousOpt)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}

	tcgClient, err := tcgplayer.NewClient(pubKey, priKey, tcgplayer.WithLogger(logger))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}

	categories, err := tcgClient.GetCategoriesDetails(ctx, []int{*categoryOpt})
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if len(categories) == 0 {
		fmt.Fprintln(stderr, "No category found with id", *categoryOpt)
		return 1
	}
	fmt.Fprintln(stderr, "Retrieved category details")

	conditions, err := tcgClient.ListCategoryConditions(ctx, *categoryOpt)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	languages, err := tcgClient.ListCategoryLanguages(ctx, *categoryOpt)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	printings, err := tcgClient.ListCategoryPrintings(ctx, *categoryOpt)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	rarities, err := tcgClient.ListCategoryRarities(ctx, *categoryOpt)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintln(stderr, "Retrieved sku metadata")

	var groups []tcgplayer.Group
	for group, err := range tcgClient.Groups(ctx, *categoryOpt) {
		if err != nil {
			fmt.Fprintln(stderr, "groups:", err)
			return 1
		}
		groups = append(groups, group)
	}
	fmt.Fprintln(stderr, "Found", len(groups), "groups")

	// The API never reports which product type a product is filed under,
	// so the type must be established at fetch time: page each type
	// separately and stamp the products with the type they answered to.
	// Each category names its own types, so ask for that category's.
	type page struct {
		productType string
		offset      int
		expected    int
	}
	var jobs []page
	totalProducts := 0
	for _, productType := range tcgplayer.ProductTypes(*categoryOpt) {
		total, err := tcgClient.TotalProducts(ctx, *categoryOpt, []string{productType})
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if total == 0 {
			continue
		}
		fmt.Fprintln(stderr, "Found", total, productType, "products")
		totalProducts += total
		for i := 0; i < total; i += tcgplayer.MaxItemsInResponse {
			jobs = append(jobs, page{productType, i, min(tcgplayer.MaxItemsInResponse, total-i)})
		}
	}
	fmt.Fprintln(stderr, "Found", totalProducts, "products")

	// The per-type totals have to account for the whole category. Counting
	// with no filter at all is the only way to see a product whose type is
	// missing from tcgplayer.ProductTypes: counting the union of that same list
	// cannot report what the list does not name.
	categoryTotal, err := tcgClient.TotalProducts(ctx, *categoryOpt, nil)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if categoryTotal > totalProducts {
		fmt.Fprintf(stderr, "the category holds %d products but its known types account for only %d, "+
			"so some product type is missing from tcgplayer.ProductTypes(%d) and its products would go undumped\n",
			categoryTotal, totalProducts, *categoryOpt)
		return 1
	}
	if categoryTotal < totalProducts {
		fmt.Fprintf(stderr, "warning: per-type totals sum to %d but the category holds %d, "+
			"so some products carry more than one type and appear once per type\n",
			totalProducts, categoryTotal)
	}

	totalPages := len(jobs)

	pages := make(chan page)
	channel := make(chan tcgplayer.Product)
	var wg sync.WaitGroup
	var failedPages, donePages atomic.Int64

	for i := 0; i < *threadOpt; i++ {
		wg.Go(func() {
			for job := range pages {
				products, err := tcgClient.ListAllProducts(ctx, *categoryOpt, []string{job.productType}, true, job.offset)
				if err != nil {
					fmt.Fprintln(stderr, job.productType, "page at offset", job.offset, "failed:", err)
					failedPages.Add(1)
				} else if len(products) != job.expected {
					fmt.Fprintf(stderr, "%s page at offset %d: expected %d products but collected %d\n", job.productType, job.offset, job.expected, len(products))
					failedPages.Add(1)
				}
				if done := donePages.Add(1); done%50 == 0 || done == int64(totalPages) {
					fmt.Fprintln(stderr, "Fetched", done, "of", totalPages, "pages")
				}
				for _, product := range products {
					product.ProductType = job.productType
					channel <- product
				}
			}
		})
	}

	go func() {
		for _, job := range jobs {
			pages <- job
		}
		close(pages)

		wg.Wait()
		close(channel)
	}()

	var products []tcgplayer.Product
	for result := range channel {
		products = append(products, result)
	}

	sortProducts(products)

	var output tcgplayer.CatalogDump
	output.Category = categories[0]
	output.Conditions = conditions
	output.Languages = languages
	output.Printings = printings
	output.Rarities = rarities
	output.Products = products
	output.Groups = groups

	if err := validateCatalog(groups, products, totalProducts, categoryTotal, failedPages.Load()); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}

	// Every check above measures the catalog against counts the API gave
	// during this run, so an API serving a fraction of the catalog, counts
	// and pages alike, passes them all. Only an earlier dump can see that.
	groupChange := compare(previousGroups, groupIDs(groups))
	productChange := compare(previousProducts, productIDs(products))
	if *summaryOpt != "" {
		if err := writeSummary(*summaryOpt, categories[0].Name, groupChange, productChange, *previousOpt != ""); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	if *previousOpt != "" {
		fmt.Fprintf(stderr, "Against the previous dump: groups +%d -%d, products +%d -%d\n",
			groupChange.added, groupChange.removed, productChange.added, productChange.removed)
		for _, err := range []error{groupChange.check("groups", *maxShrinkOpt), productChange.check("products", *maxShrinkOpt)} {
			if err != nil {
				fmt.Fprintln(stderr, err)
				return 1
			}
		}
	}

	enc := json.NewEncoder(stdout)
	if prettyOpt {
		enc.SetIndent("", "  ")
	}
	if err := enc.Encode(output); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintln(stderr, "Dumped", len(products), "products and", len(groups), "groups")

	return 0
}

// sortProducts orders products by id, and a product filed under two types by
// type, so the same catalog always writes the same bytes whatever order the
// workers handed its pages over in
func sortProducts(products []tcgplayer.Product) {
	slices.SortFunc(products, func(a, b tcgplayer.Product) int {
		return cmp.Or(cmp.Compare(a.ProductID, b.ProductID), strings.Compare(a.ProductType, b.ProductType))
	})
}

// validateCatalog checks identities as well as counts before any JSON is written.
// Counts are a snapshot, so a catalog changing during pagination can still
// require a retry; they cannot establish an atomic view of the remote catalog.
// The groups come from tcgplayer.Groups, which has already checked their count
// and that none repeats.
func validateCatalog(groups []tcgplayer.Group, products []tcgplayer.Product, totalProducts, categoryTotal int, failedPages int64) error {
	if failedPages != 0 {
		return fmt.Errorf("%d pages failed to download", failedPages)
	}
	if len(products) != totalProducts {
		return fmt.Errorf("expected %d products but collected %d", totalProducts, len(products))
	}
	groupIDs := make(map[int]bool, len(groups))
	for _, group := range groups {
		groupIDs[group.GroupID] = true
	}
	productIDs := make(map[int]bool, len(products))
	type membership struct {
		id          int
		productType string
	}
	memberships := make(map[membership]bool, len(products))
	for _, product := range products {
		key := membership{product.ProductID, product.ProductType}
		if memberships[key] {
			return fmt.Errorf("duplicate product %d within type %q", product.ProductID, product.ProductType)
		}
		memberships[key] = true
		productIDs[product.ProductID] = true
		if !groupIDs[product.GroupID] {
			return fmt.Errorf("product %d references missing group %d", product.ProductID, product.GroupID)
		}
	}
	if len(productIDs) != categoryTotal {
		return fmt.Errorf("expected %d unique products but collected %d", categoryTotal, len(productIDs))
	}
	return nil
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
