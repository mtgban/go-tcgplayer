// Package tcgplayer is a client for the TCGplayer catalog and pricing
// API, and defines the format of the catalog dumps cmd/tcgdumper writes.
package tcgplayer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/go-retryablehttp"
	"golang.org/x/sync/singleflight"
	"golang.org/x/time/rate"
)

const (
	// MaxItemsInResponse is the largest page a listing endpoint returns
	MaxItemsInResponse = 100
	// MaxIDsInRequest is the most ids a batched endpoint accepts
	MaxIDsInRequest = 250
)

const tcgAPIVersion = "v1.39.0"

// Endpoint URLs, overridable for testing
var (
	TokenURL = "https://api.tcgplayer.com/token"

	CatalogCategoriesURL = "https://api.tcgplayer.com/" + tcgAPIVersion + "/catalog/categories"
	CatalogProductsURL   = "https://api.tcgplayer.com/" + tcgAPIVersion + "/catalog/products"
	CatalogGroupsURL     = "https://api.tcgplayer.com/" + tcgAPIVersion + "/catalog/groups"

	PricingProductURL = "https://api.tcgplayer.com/" + tcgAPIVersion + "/pricing/product"
	PricingSKUURL     = "https://api.tcgplayer.com/" + tcgAPIVersion + "/pricing/sku"
)

// All active categories on the platform
const (
	CategoryMagic = iota + 1
	CategoryYuGiOh
	CategoryPokemon
	CategoryAxisAllies
	CategoryBoardgames
	CategoryDDMiniatures
	CategoryEpic
	CategoryHeroclix
	CategoryMonsterpocalypse
	CategoryRedakai
	CategoryStarWarsMiniatures
	CategoryWorldOfWarcraftMiniatures
	CategoryWoW
	CategorySupplies
	CategoryOrganizersStores
	CategoryCardfightVanguard
	CategoryForceOfWill
	CategoryDiceMasters
	CategoryFutureCardBuddyFight
	CategoryWeissSchwarz
	_ // 21, My Little Pony: listed by the platform, serves no groups
	CategoryTCGplayer
	CategoryDragonBallZ
	CategoryFinalFantasy
	CategoryUniVersus
	CategoryStarWarsDestiny
	CategoryDragonBallSuper
	CategoryDragoborne
	CategoryFunko
	CategoryMetaX
	CategoryCardSleeves
	CategoryDeckBoxes
	CategoryCardStorageTins
	CategoryLifeCounters
	CategoryPlaymats
	CategoryZombieWorldOrder
	CategoryTheCasterChronicles
	CategoryMyLittlePony
	CategoryWarhammerBooks
	CategoryWarhammerBigBoxGames
	CategoryWarhammerBoxSets
	CategoryWarhammerClampacks
	CategoryCitadelPaints
	CategoryCitadelTools
	CategoryWarhammerGameAccessories
	CategoryBooks
	CategoryExodus
	CategoryLightseekers
	CategoryProtectivePages
	CategoryStorageAlbums
	CategoryCollectibleStorage
	CategorySupplyBundles
	CategoryMunchkin
	CategoryWarhammerAgeOfSigmarChampions
	CategoryArchitect
	CategoryBulkLots
	CategoryTransformers
	CategoryBakugan
	CategoryKeyForge
	CategoryChronoClashSystem
	CategoryArgentSaga
	CategoryFleshAndBlood
	CategoryDigimon
	CategoryAlternateSouls
	CategoryGateRuler
	CategoryMetaZoo
	CategoryWIXOSS
	CategoryOnePiece
	CategoryMarvelComics
	CategoryDCComics
	CategoryLorcana
	CategoryBattleSpiritsSaga
	CategoryShadowverseEvolve
	CategoryGrandArchive
	CategoryAkora
	CategoryKryptik
	CategorySorceryContestedRealm
	CategoryAlphaClash
	CategoryStarWarsUnlimited
	CategoryDragonBallSuperFusionWorld
	CategoryUnionArena
	CategoryTCGplayerSupplies
	CategoryElestrals
	CategoryNeopetsBattledome
	CategoryPokemonJapan
	CategoryGundam
	CategoryHololive
	CategoryGodzilla
	CategoryRiftbound
	CategoryCookieRunBraverse
	CategoryPalworld
	CategoryCyberpunk
	CategoryNaruto
	CategoryRushOfIkorr
	CategoryHellbreak

	// categoryCount is one past the last category, so a test can walk
	// every one of them and notice a category added without the product
	// types it files under.
	categoryCount
)

// Categories returns every category id up to the last one the package
// names, in order. That includes 21, which the platform lists without
// serving anything under it and which has no constant.
func Categories() []int {
	out := make([]int, 0, categoryCount-1)
	for id := 1; id < categoryCount; id++ {
		out = append(out, id)
	}
	return out
}

// allProductTypes lists every product type name the platform uses. No
// category files products under all of them; ProductTypes reports the ones
// a given category actually uses.
var allProductTypes = []string{
	"3D Tokens",
	"3x Magic Booster Packs",
	"All 5 Intro Packs",
	"BakuCores",
	"Booster Battle Pack",
	"Booster Box",
	"Booster Pack",
	"Box Sets",
	"Bulk Lot",
	"Cards",
	"D & D Miniatures",
	"Dragoborne Sealed Products",
	"Dragon Ball Super Sealed Products",
	"Dragon Ball Super Singles",
	"Fat Pack",
	"Final Fantasy Sealed Products",
	"Final Fantasy Singles",
	"Funko Products",
	"Gift Card",
	"Heroclix",
	"Intro Pack",
	"Intro Pack Display",
	"Magic Booster Box Case",
	"Magic Deck Pack",
	"Osprey Publishing",
	"Precon/Event Decks",
	"Sealed Product",
	"Sealed Products",
	"Star Wars: Destiny Sealed Products",
	"Star Wars: Destiny Singles",
	"Supplies",
	"Tin",
	"Tokens",
	"UFS Sealed Products",
	"UFS Singles",
	"YGO Start Decks",
}

// productTypesByCategory holds the product types each category files its
// products under. Asking for only these keeps a dump from paging types the
// category never uses, and keeps it from missing the ones it does: the
// entries below were read off the platform and each accounts for its
// category's whole product count. Categories absent from the map are ones
// whose vocabulary is not known; ProductTypes falls back to every name for
// them, which a caller counting its results will find comes up short.
var productTypesByCategory = map[int][]string{
	CategoryMagic:                         {"3x Magic Booster Packs", "All 5 Intro Packs", "Booster Battle Pack", "Booster Box", "Booster Pack", "Box Sets", "Cards", "Fat Pack", "Intro Pack", "Intro Pack Display", "Magic Booster Box Case", "Magic Deck Pack", "Precon/Event Decks", "Sealed Products"},
	CategoryYuGiOh:                        {"Booster Box", "Booster Pack", "Box Sets", "Cards", "Fat Pack", "Intro Pack", "Magic Booster Box Case", "Sealed Products", "Tin", "YGO Start Decks"},
	CategoryPokemon:                       {"Cards", "Sealed Products"},
	CategoryDDMiniatures:                  {"D & D Miniatures"},
	CategoryEpic:                          {"Cards"},
	CategoryHeroclix:                      {"Heroclix", "Sealed Products"},
	CategoryWoW:                           {"Booster Box", "Booster Pack", "Cards", "Sealed Products"},
	CategoryCardfightVanguard:             {"Cards", "Intro Pack", "Sealed Products"},
	CategoryForceOfWill:                   {"Cards", "Sealed Products"},
	CategoryDiceMasters:                   {"Cards", "Sealed Products"},
	CategoryFutureCardBuddyFight:          {"Cards", "Sealed Products"},
	CategoryWeissSchwarz:                  {"Cards", "Sealed Products"},
	CategoryTCGplayer:                     {"Gift Card"},
	CategoryDragonBallZ:                   {"Cards", "Sealed Products"},
	CategoryFinalFantasy:                  {"Final Fantasy Sealed Products", "Final Fantasy Singles"},
	CategoryUniVersus:                     {"UFS Sealed Products", "UFS Singles"},
	CategoryStarWarsDestiny:               {"Star Wars: Destiny Sealed Products", "Star Wars: Destiny Singles"},
	CategoryDragonBallSuper:               {"Dragon Ball Super Sealed Products", "Dragon Ball Super Singles"},
	CategoryDragoborne:                    {"Cards", "Dragoborne Sealed Products"},
	CategoryFunko:                         {"Funko Products"},
	CategoryMetaX:                         {"Cards", "Sealed Products"},
	CategoryCardSleeves:                   {"Supplies"},
	CategoryDeckBoxes:                     {"Supplies"},
	CategoryCardStorageTins:               {"Supplies"},
	CategoryLifeCounters:                  {"3D Tokens", "Sealed Products", "Supplies", "Tokens"},
	CategoryPlaymats:                      {"Supplies"},
	CategoryZombieWorldOrder:              {"Cards", "Sealed Products"},
	CategoryTheCasterChronicles:           {"Cards", "Sealed Products"},
	CategoryMyLittlePony:                  {"Sealed Products"},
	CategoryBooks:                         {"Osprey Publishing"},
	CategoryExodus:                        {"Cards", "Sealed Products"},
	CategoryLightseekers:                  {"Cards", "Sealed Products"},
	CategoryProtectivePages:               {"Supplies"},
	CategoryStorageAlbums:                 {"Supplies"},
	CategoryCollectibleStorage:            {"Supplies"},
	CategorySupplyBundles:                 {"Supplies"},
	CategoryMunchkin:                      {"Cards", "Sealed Products"},
	CategoryWarhammerAgeOfSigmarChampions: {"Cards", "Sealed Products"},
	CategoryBulkLots:                      {"Bulk Lot"},
	CategoryTransformers:                  {"Cards", "Sealed Products"},
	CategoryBakugan:                       {"BakuCores", "Cards", "Sealed Products"},
	CategoryKeyForge:                      {"Sealed Products"},
	CategoryChronoClashSystem:             {"Cards", "Sealed Products"},
	CategoryArgentSaga:                    {"Cards", "Sealed Products"},
	CategoryFleshAndBlood:                 {"Cards", "Sealed Products"},
	CategoryDigimon:                       {"Cards", "Sealed Products"},
	CategoryAlternateSouls:                {"Sealed Products"},
	CategoryGateRuler:                     {"Cards", "Sealed Products"},
	CategoryMetaZoo:                       {"Cards", "Sealed Products"},
	CategoryWIXOSS:                        {"Cards", "Sealed Products"},
	CategoryOnePiece:                      {"Cards", "Sealed Products"},
	CategoryLorcana:                       {"Cards", "Sealed Products"},
	CategoryBattleSpiritsSaga:             {"Cards", "Sealed Product"},
	CategoryShadowverseEvolve:             {"Cards", "Sealed Product"},
	CategoryGrandArchive:                  {"Cards", "Sealed Product"},
	CategoryAkora:                         {"Cards", "Sealed Product"},
	CategoryKryptik:                       {"Cards", "Sealed Product"},
	CategorySorceryContestedRealm:         {"Cards", "Sealed Products"},
	CategoryAlphaClash:                    {"Cards", "Sealed Products"},
	CategoryStarWarsUnlimited:             {"Cards", "Sealed Products"},
	CategoryDragonBallSuperFusionWorld:    {"Cards", "Sealed Products"},
	CategoryUnionArena:                    {"Cards", "Sealed Products"},
	CategoryTCGplayerSupplies:             {"Sealed Products"},
	CategoryElestrals:                     {"Cards", "Sealed Products"},
	CategoryPokemonJapan:                  {"Cards", "Sealed Products"},
	CategoryGundam:                        {"Cards", "Sealed Products"},
	CategoryHololive:                      {"Cards", "Sealed Products"},
	CategoryGodzilla:                      {"Cards", "Sealed Products"},
	CategoryRiftbound:                     {"Cards", "Sealed Products"},
	CategoryCookieRunBraverse:             {"Cards", "Sealed Products"},
	CategoryPalworld:                      {"Cards", "Sealed Products"},
	CategoryCyberpunk:                     {"Cards", "Sealed Products"},
	CategoryNaruto:                        {"Cards", "Sealed Products"},
	CategoryRushOfIkorr:                   {"Cards", "Sealed Products"},
	CategoryHellbreak:                     {"Cards", "Sealed Products"},
}

// ProductTypes returns the product types the given category files its
// products under, or every known type when the category is not listed.
func ProductTypes(category int) []string {
	if types, found := productTypesByCategory[category]; found {
		return slices.Clone(types)
	}
	return AllProductTypes()
}

// AllProductTypes returns every product type name the platform uses. No
// category files products under all of them, so it is not a filter for any
// one category; ProductTypes is.
func AllProductTypes() []string {
	return slices.Clone(allProductTypes)
}

// isSinglesType reports whether a product type holds single cards. Most
// categories call it Cards; the ones that name it after themselves suffix
// the game with Singles, as Dragon Ball Super Singles does. No category
// uses more than one of them.
func isSinglesType(productType string) bool {
	return productType == "Cards" || strings.HasSuffix(productType, " Singles")
}

// SinglesProductTypes returns the product types the given category files
// single cards under. It is empty for the categories that sell none, such
// as supplies and storage, and never nil: nil asks ListAllProducts and
// TotalProducts for every product, which is not what "no singles" means.
func SinglesProductTypes(category int) []string {
	out := []string{}
	for _, productType := range ProductTypes(category) {
		if isSinglesType(productType) {
			out = append(out, productType)
		}
	}
	return out
}

// SealedProductTypes returns the product types the given category files
// everything other than single cards under, sealed products above all. It is
// empty, never nil, for a category that sells only singles, such as Epic.
func SealedProductTypes(category int) []string {
	out := []string{}
	for _, productType := range ProductTypes(category) {
		if !isSinglesType(productType) {
			out = append(out, productType)
		}
	}
	return out
}

// Client talks to the TCGplayer API, holding the credentials every call
// needs. It acquires and refreshes bearer tokens on demand, holds requests
// to a rate limit, and retries the ones that fail transiently. A Client is
// safe for concurrent use.
type Client struct {
	client *retryablehttp.Client
}

// Option configures a Client as NewClient builds it
type Option func(*options)

type options struct {
	logger *slog.Logger
}

// WithLogger has the Client report each transient failure to logger, at Warn,
// before it retries. Without it the retries are silent, and a run slowed by
// throttling looks the same as one slowed by nothing.
func WithLogger(logger *slog.Logger) Option {
	return func(o *options) { o.logger = logger }
}

// NewClient returns a Client authenticating with the given key pair. Both
// keys are required. No request is made here: the first token is acquired
// by the first call that needs one.
func NewClient(publicKey, privateKey string, opts ...Option) (*Client, error) {
	if publicKey == "" || privateKey == "" {
		return nil, errors.New("missing public or private key")
	}
	var o options
	for _, opt := range opts {
		opt(&o)
	}

	tokenClient := retryablehttp.NewClient()
	tokenClient.Logger = nil
	tokenClient.HTTPClient.Timeout = time.Minute
	tokenClient.CheckRetry = func(ctx context.Context, resp *http.Response, err error) (bool, error) {
		retry, rerr := retryablehttp.DefaultRetryPolicy(ctx, resp, err)
		if retry {
			o.logTransient(resp, err)
		}
		return retry, rerr
	}

	tcg := Client{}
	tcg.client = retryablehttp.NewClient()
	tcg.client.Logger = nil
	// Bound each attempt so a stalled connection surfaces as a
	// retryable error instead of hanging the caller forever
	tcg.client.HTTPClient.Timeout = 2 * time.Minute
	// Do not retry requests that failed acquiring a token: the token
	// client has its own retries, going through them again would only
	// multiply attempts and backoff on credentials that cannot work
	tcg.client.CheckRetry = func(ctx context.Context, resp *http.Response, err error) (bool, error) {
		var terr *tokenError
		if errors.As(err, &terr) {
			return false, err
		}
		retry, rerr := retryablehttp.DefaultRetryPolicy(ctx, resp, err)
		if retry {
			o.logTransient(resp, err)
		}
		return retry, rerr
	}
	tcg.client.HTTPClient.Transport = &authTransport{
		parent:      tcg.client.HTTPClient.Transport,
		tokenClient: tokenClient,
		publicKey:   publicKey,
		privateKey:  privateKey,

		// Set a relatively high rate to prevent unexpected limits later
		limiter: rate.NewLimiter(80, 20),
	}
	return &tcg, nil
}

// logTransient reports a failure the retry policy reads as transient. The
// client retries it unless the attempts are spent, when the caller gets the
// error instead.
func (o *options) logTransient(resp *http.Response, err error) {
	if o.logger == nil {
		return
	}
	if resp != nil {
		o.logger.Warn("tcgplayer: transient failure", "status", resp.StatusCode, "url", resp.Request.URL.String())
		return
	}
	o.logger.Warn("tcgplayer: transient failure", "error", err)
}

type authTransport struct {
	sf          singleflight.Group
	parent      http.RoundTripper
	tokenClient *retryablehttp.Client
	publicKey   string
	privateKey  string
	token       string
	expires     time.Time
	limiter     *rate.Limiter
	mtx         sync.RWMutex
}

// tokenError marks a token acquisition failure that has already been
// through the token client retries and must not be retried again
type tokenError struct {
	err error
}

func (e *tokenError) Error() string { return e.err.Error() }
func (e *tokenError) Unwrap() error { return e.err }

func (t *authTransport) requestToken(ctx context.Context) (string, time.Time, error) {
	params := url.Values{}
	params.Set("grant_type", "client_credentials")
	params.Set("client_id", t.publicKey)
	params.Set("client_secret", t.privateKey)
	payload := strings.NewReader(params.Encode())

	req, err := retryablehttp.NewRequestWithContext(ctx, http.MethodPost, TokenURL, payload)
	if err != nil {
		return "", time.Time{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := t.tokenClient.Do(req)
	if err != nil {
		return "", time.Time{}, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", time.Time{}, err
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", time.Time{}, fmt.Errorf("token http %d: %s", resp.StatusCode, string(data))
	}

	var response struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"` // seconds
	}
	err = json.Unmarshal(data, &response)
	if err != nil {
		return "", time.Time{}, err
	}

	// Measured from receive time, this slightly overestimates the real
	// validity window; the refresh buffer in RoundTrip absorbs the skew
	expires := time.Now().Add(time.Duration(response.ExpiresIn) * time.Second)
	return response.AccessToken, expires, nil
}

// usable returns the held token when it is still good for a request and is
// not the one the server just rejected
func (t *authTransport) usable(rejected string) (string, bool) {
	t.mtx.RLock()
	defer t.mtx.RUnlock()
	if t.token == "" || t.token == rejected || time.Now().After(t.expires.Add(-5*time.Minute)) {
		return "", false
	}
	return t.token, true
}

// currentToken returns a token to send, acquiring a new one when none is
// held, the held one is near expiry, or it is the one rejected
func (t *authTransport) currentToken(ctx context.Context, rejected string) (string, error) {
	if token, ok := t.usable(rejected); ok {
		return token, nil
	}
	return t.refreshToken(ctx, rejected)
}

func (t *authTransport) refreshToken(ctx context.Context, rejected string) (string, error) {
	// One fetch serves every concurrent caller. It runs on no caller's
	// cancellation, so one caller giving up does not fail the others; each
	// caller still stops waiting when its own context ends.
	ch := t.sf.DoChan("oauth_token", func() (any, error) {
		// A fetch that finished while this caller queued may have left a
		// token it can use
		if token, ok := t.usable(rejected); ok {
			return token, nil
		}
		tok, exp, err := t.requestToken(context.WithoutCancel(ctx))
		if err != nil {
			return nil, err
		}
		t.mtx.Lock()
		t.token, t.expires = tok, exp
		t.mtx.Unlock()
		return tok, nil
	})

	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return "", res.Err
		}
		token, ok := res.Val.(string)
		if !ok {
			return "", fmt.Errorf("token flight returned %T, not a string", res.Val)
		}
		return token, nil
	}
}

// RoundTrip sends req with a valid bearer token. A token the server rejects
// before its expiry, as after a key rotation, is replaced and the request
// sent once more; a second rejection is the answer.
func (t *authTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, token, err := t.send(req, req.Body, "")
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, err
	}

	// A body already read cannot be sent again
	body := req.Body
	if body != nil && body != http.NoBody {
		if req.GetBody == nil {
			return resp, nil
		}
		body, err = req.GetBody()
		if err != nil {
			return resp, nil
		}
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()

	resp, _, err = t.send(req, body, token)
	return resp, err
}

// send waits for the rate limiter and sends a copy of req carrying body and
// a token other than rejected, returning the token it used
func (t *authTransport) send(req *http.Request, body io.ReadCloser, rejected string) (*http.Response, string, error) {
	err := t.limiter.Wait(req.Context())
	if err != nil {
		return nil, "", err
	}

	token, err := t.currentToken(req.Context(), rejected)
	if err != nil {
		return nil, "", &tokenError{err}
	}

	// RoundTrippers must not modify the original request
	out := req.Clone(req.Context())
	out.Body = body
	out.Header.Set("Authorization", "Bearer "+token)

	// Not strictly needed, but shield for an unset parent
	rt := t.parent
	if rt == nil {
		rt = http.DefaultTransport
	}
	resp, err := rt.RoundTrip(out)
	return resp, token, err
}

// BaseResponse is the envelope every endpoint wraps its payload in. Results
// is left raw for the caller to decode into the type the endpoint returns.
type BaseResponse struct {
	TotalItems int             `json:"totalItems"`
	Success    bool            `json:"success"`
	Errors     []string        `json:"errors"`
	Results    json.RawMessage `json:"results"`
}

// APIError is a request the API answered with an error envelope, keeping
// the http status the message arrived under
type APIError struct {
	StatusCode int
	Messages   []string
}

// Error joins the messages the API reported
func (e *APIError) Error() string {
	return strings.Join(e.Messages, " ")
}

// Get performs an authenticated GET request against link and parses the
// response envelope, leaving its payload for the caller to decode
func (tcg *Client) Get(ctx context.Context, link string) (*BaseResponse, error) {
	req, err := retryablehttp.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return nil, err
	}

	resp, err := tcg.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	var response BaseResponse
	err = json.Unmarshal(data, &response)
	if err != nil {
		// Not an envelope (e.g. an error page from a proxy), report
		// the http status when the request failed
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("http %d: %s", resp.StatusCode, string(data))
		}
		return nil, fmt.Errorf("%w: %s", err, string(data))
	}
	// Prefer the error messages reported by the API when present,
	// otherwise fall back to the raw status and body
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if len(response.Errors) > 0 {
			return nil, &APIError{StatusCode: resp.StatusCode, Messages: response.Errors}
		}
		return nil, fmt.Errorf("http %d: %s", resp.StatusCode, string(data))
	}

	return &response, nil
}

// TotalProducts reports how many products a category holds, narrowed to the
// given product types. A nil list counts every product; an empty one is an
// error, since it names nothing to count.
func (tcg *Client) TotalProducts(ctx context.Context, category int, productTypes []string) (int, error) {
	if err := checkProductTypes(productTypes); err != nil {
		return 0, err
	}
	return tcg.queryTotal(ctx, CatalogProductsURL, category, productTypes)
}

// TotalGroups reports how many groups a category holds
func (tcg *Client) TotalGroups(ctx context.Context, category int) (int, error) {
	return tcg.queryTotal(ctx, CatalogGroupsURL, category, nil)
}

// TotalCategories reports how many categories the platform holds
func (tcg *Client) TotalCategories(ctx context.Context) (int, error) {
	return tcg.queryTotal(ctx, CatalogCategoriesURL, 0, nil)
}

// queryTotal reports how many items a full listing would return
func (tcg *Client) queryTotal(ctx context.Context, link string, category int, productTypes []string) (int, error) {
	u, err := url.Parse(link)
	if err != nil {
		return 0, err
	}
	v := url.Values{}
	if category > 0 {
		v.Set("categoryId", fmt.Sprint(category))
	}
	if productTypes != nil {
		v.Set("productTypes", strings.Join(productTypes, ","))
	}
	v.Set("limit", fmt.Sprint(1))
	u.RawQuery = v.Encode()

	response, err := tcg.Get(ctx, u.String())
	// The API reports an empty result set as a not-found error rather
	// than a zero count, so for a total that is the answer, not a failure
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return response.TotalItems, nil
}

// errNoProductTypes is a product type filter naming no types. The API reads
// a missing filter as every product, so a caller with nothing to ask for
// would otherwise be handed the whole category.
var errNoProductTypes = errors.New("empty product type filter: pass nil to ask for every product")

func checkProductTypes(productTypes []string) error {
	if productTypes != nil && len(productTypes) == 0 {
		return errNoProductTypes
	}
	return nil
}

// Printing is a finish a category's cards are printed in, such as Foil
type Printing struct {
	PrintingID   int    `json:"printingId"`
	Name         string `json:"name"`
	DisplayOrder int    `json:"displayOrder"`
	ModifiedOn   string `json:"modifiedOn"`
}

// ListCategoryPrintings returns the printings a category's skus reference
func (tcg *Client) ListCategoryPrintings(ctx context.Context, category int) ([]Printing, error) {
	resp, err := tcg.Get(ctx, fmt.Sprintf("%s/%d/printings", CatalogCategoriesURL, category))
	if err != nil {
		return nil, err
	}

	var out []Printing
	err = json.Unmarshal(resp.Results, &out)
	if err != nil {
		return nil, err
	}

	return out, nil
}

// Condition is a grade a category's products are sold in, such as Near Mint
type Condition struct {
	ConditionID  int    `json:"conditionId"`
	Name         string `json:"name"`
	Abbreviation string `json:"abbreviation"`
	DisplayOrder int    `json:"displayOrder"`
}

// ListCategoryConditions returns the conditions a category's skus reference
func (tcg *Client) ListCategoryConditions(ctx context.Context, category int) ([]Condition, error) {
	resp, err := tcg.Get(ctx, fmt.Sprintf("%s/%d/conditions", CatalogCategoriesURL, category))
	if err != nil {
		return nil, err
	}

	var out []Condition
	err = json.Unmarshal(resp.Results, &out)
	if err != nil {
		return nil, err
	}

	return out, nil
}

// Language is a language a category's products are printed in
type Language struct {
	LanguageID   int    `json:"languageId"`
	Name         string `json:"name"`
	Abbreviation string `json:"abbr"`
}

// ListCategoryLanguages returns the languages a category's skus reference
func (tcg *Client) ListCategoryLanguages(ctx context.Context, category int) ([]Language, error) {
	resp, err := tcg.Get(ctx, fmt.Sprintf("%s/%d/languages", CatalogCategoriesURL, category))
	if err != nil {
		return nil, err
	}

	var out []Language
	err = json.Unmarshal(resp.Results, &out)
	if err != nil {
		return nil, err
	}

	return out, nil
}

// Rarity is a rarity a category's cards are printed at
type Rarity struct {
	RarityID    int    `json:"rarityId"`
	DisplayText string `json:"displayText"`
	DBValue     string `json:"dbValue"`
}

// ListCategoryRarities returns the rarities a category's products carry
func (tcg *Client) ListCategoryRarities(ctx context.Context, category int) ([]Rarity, error) {
	resp, err := tcg.Get(ctx, fmt.Sprintf("%s/%d/rarities", CatalogCategoriesURL, category))
	if err != nil {
		return nil, err
	}

	var out []Rarity
	err = json.Unmarshal(resp.Results, &out)
	if err != nil {
		return nil, err
	}

	return out, nil
}

// Product is a single item in the catalog, a card or a sealed product
type Product struct {
	ProductID  int    `json:"productId"`
	Name       string `json:"name"`
	CleanName  string `json:"cleanName"`
	ImageURL   string `json:"imageUrl"`
	GroupID    int    `json:"groupId"`
	CategoryID int    `json:"categoryId"`
	URL        string `json:"url"`
	ModifiedOn string `json:"modifiedOn"`
	ImageCount int    `json:"imageCount"`

	// Sent for every product, presale or not. Nil only in a dump written
	// before the package decoded it.
	PresaleInfo *PresaleInfo `json:"presaleInfo,omitempty"`

	// Never returned by the API, which does not report the product type a
	// product is filed under; tcgdumper stamps the type it fetched the
	// product by, so it is present in catalog dumps only
	ProductType string `json:"productType,omitempty"`

	// Only available for catalog API calls
	Skus []SKU `json:"skus,omitempty"`
	// Only available for catalog API calls
	ExtendedData []ExtendedField `json:"extendedData,omitempty"`
}

// ExtendedField is one extendedData entry, a key the catalog files under a
// product, such as Number or Rarity. Name is the key Product.Extended looks
// up; DisplayName is the storefront's label for it.
type ExtendedField struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	Value       string `json:"value"`
}

// PresaleInfo is a product's release status. ReleasedOn is set for presale
// products and for some already released, and Note carries the storefront's
// caveat on a presale, that details may change until release.
type PresaleInfo struct {
	IsPresale  bool   `json:"isPresale"`
	ReleasedOn string `json:"releasedOn,omitempty"`
	Note       string `json:"note,omitempty"`
}

// GetProductsDetails returns the details of the given products, at most
// MaxIDsInRequest of them per call. Pass includeSkus to have each product
// carry the skus it is sold as.
func (tcg *Client) GetProductsDetails(ctx context.Context, productIDs []int, includeSkus bool) ([]Product, error) {
	if len(productIDs) == 0 {
		return nil, errors.New("no ids in request")
	}
	if len(productIDs) > MaxIDsInRequest {
		return nil, errors.New("too many ids in request")
	}

	ids := ints2strings(productIDs)
	link := CatalogProductsURL + "/" + strings.Join(ids, ",")

	u, err := url.Parse(link)
	if err != nil {
		return nil, err
	}

	v := url.Values{}
	v.Set("getExtendedFields", "true")
	if includeSkus {
		v.Set("includeSkus", "true")
	}

	u.RawQuery = v.Encode()

	resp, err := tcg.Get(ctx, u.String())
	if err != nil {
		return nil, err
	}

	var out []Product
	err = json.Unmarshal(resp.Results, &out)
	if err != nil {
		return nil, err
	}

	return out, nil
}

// ListAllProducts returns one page of a category's products, starting at
// offset and holding at most MaxItemsInResponse of them, narrowed to the given
// product types. A nil list asks for every product; an empty one is an error.
// Pair it with TotalProducts to walk a whole category.
func (tcg *Client) ListAllProducts(ctx context.Context, category int, productTypes []string, includeSkus bool, offset int) ([]Product, error) {
	if err := checkProductTypes(productTypes); err != nil {
		return nil, err
	}
	u, err := url.Parse(CatalogProductsURL)
	if err != nil {
		return nil, err
	}

	v := url.Values{}
	v.Set("getExtendedFields", "true")
	v.Set("categoryId", fmt.Sprint(category))
	if productTypes != nil {
		v.Set("productTypes", strings.Join(productTypes, ","))
	}
	if includeSkus {
		v.Set("includeSkus", "true")
	}
	v.Set("offset", fmt.Sprint(offset))
	v.Set("limit", fmt.Sprint(MaxItemsInResponse))
	u.RawQuery = v.Encode()

	resp, err := tcg.Get(ctx, u.String())
	if err != nil {
		return nil, err
	}

	var out []Product
	err = json.Unmarshal(resp.Results, &out)
	if err != nil {
		return nil, err
	}

	return out, nil
}

// SKU is a sellable variant of a product: one combination of language,
// printing and condition
type SKU struct {
	SKUID       int `json:"skuId"`
	ProductID   int `json:"productId"`
	LanguageID  int `json:"languageId"`
	PrintingID  int `json:"printingId"`
	ConditionID int `json:"conditionId"`
}

// ListProductSKUs returns the skus a product is sold as
func (tcg *Client) ListProductSKUs(ctx context.Context, productID int) ([]SKU, error) {
	link := fmt.Sprintf("%s/%d/skus", CatalogProductsURL, productID)
	resp, err := tcg.Get(ctx, link)
	if err != nil {
		return nil, err
	}

	var out []SKU
	err = json.Unmarshal(resp.Results, &out)
	if err != nil {
		return nil, err
	}

	return out, nil
}

// Group is a set, expansion or other collection a category files its
// products under
type Group struct {
	GroupID      int    `json:"groupId"`
	Name         string `json:"name"`
	Abbreviation string `json:"abbreviation"`
	Supplemental bool   `json:"isSupplemental"`
	PublishedOn  string `json:"publishedOn"`
	ModifiedOn   string `json:"modifiedOn"`
	CategoryID   int    `json:"categoryId"`
}

// ListAllCategoryGroups returns one page of a category's groups, starting
// at offset and holding at most MaxItemsInResponse of them. Pair it with
// TotalGroups to walk a whole category.
func (tcg *Client) ListAllCategoryGroups(ctx context.Context, category, offset int) ([]Group, error) {
	u, err := url.Parse(CatalogGroupsURL)
	if err != nil {
		return nil, err
	}
	v := url.Values{}
	v.Set("categoryId", fmt.Sprint(category))
	v.Set("offset", fmt.Sprint(offset))
	v.Set("limit", fmt.Sprint(MaxItemsInResponse))
	u.RawQuery = v.Encode()

	resp, err := tcg.Get(ctx, u.String())
	if err != nil {
		return nil, err
	}

	var out []Group
	err = json.Unmarshal(resp.Results, &out)
	if err != nil {
		return nil, err
	}

	return out, nil
}

// Products walks every product of a category narrowed to productTypes, nil
// for every product, as ListAllProducts pages them. It counts first and checks
// each page against its share of that count, and each product id against
// those already yielded, so a page answering short, or a shift that repeats
// one product in place of another, ends the walk with an error rather than
// passing for a whole category. An error ends the walk: what was yielded
// before it is not the whole set.
func (tcg *Client) Products(ctx context.Context, category int, productTypes []string, includeSkus bool) iter.Seq2[Product, error] {
	return func(yield func(Product, error) bool) {
		total, err := tcg.TotalProducts(ctx, category, productTypes)
		if err != nil {
			yield(Product{}, err)
			return
		}
		walkPages(total, func(offset int) ([]Product, error) {
			return tcg.ListAllProducts(ctx, category, productTypes, includeSkus, offset)
		}, func(p Product) int { return p.ProductID }, yield)
	}
}

// Groups walks every group of a category as ListAllCategoryGroups pages
// them, with the checks Products makes.
func (tcg *Client) Groups(ctx context.Context, category int) iter.Seq2[Group, error] {
	return func(yield func(Group, error) bool) {
		total, err := tcg.TotalGroups(ctx, category)
		if err != nil {
			yield(Group{}, err)
			return
		}
		walkPages(total, func(offset int) ([]Group, error) {
			return tcg.ListAllCategoryGroups(ctx, category, offset)
		}, func(g Group) int { return g.GroupID }, yield)
	}
}

// walkPages yields the total items page fetches, a page of
// MaxItemsInResponse at a time, failing on a page holding other than its
// share of total or on an id seen before
func walkPages[T any](total int, page func(offset int) ([]T, error), id func(T) int, yield func(T, error) bool) {
	var zero T
	seen := make(map[int]bool, total)
	for offset := 0; offset < total; offset += MaxItemsInResponse {
		items, err := page(offset)
		if err != nil {
			yield(zero, err)
			return
		}
		if want := min(MaxItemsInResponse, total-offset); len(items) != want {
			yield(zero, fmt.Errorf("page at offset %d holds %d items, want %d of %d", offset, len(items), want, total))
			return
		}
		for _, item := range items {
			if seen[id(item)] {
				yield(zero, fmt.Errorf("id %d appears twice, so the listing shifted while it was paged", id(item)))
				return
			}
			seen[id(item)] = true
			if !yield(item, nil) {
				return
			}
		}
	}
}

// Category is a game or product line the catalog is split into, such as
// Magic
type Category struct {
	CategoryID        int    `json:"categoryId"`
	Name              string `json:"name"`
	ModifiedOn        string `json:"modifiedOn"`
	DisplayName       string `json:"displayName"`
	SeoCategoryName   string `json:"seoCategoryName"`
	SealedLabel       string `json:"sealedLabel"`
	NonSealedLabel    string `json:"nonSealedLabel"`
	ConditionGuideURL string `json:"conditionGuideUrl"`
	IsScannable       bool   `json:"isScannable"`
	Popularity        int    `json:"popularity"`
	IsDirect          bool   `json:"isDirect"`

	// The storefront's own copy for the category's page
	CategoryDescription string `json:"categoryDescription"`
	CategoryPageTitle   string `json:"categoryPageTitle"`
}

// GetCategoriesDetails returns the details of the given categories, at most
// MaxIDsInRequest of them per call
func (tcg *Client) GetCategoriesDetails(ctx context.Context, categoryIDs []int) ([]Category, error) {
	if len(categoryIDs) == 0 {
		return nil, errors.New("no ids in request")
	}
	if len(categoryIDs) > MaxIDsInRequest {
		return nil, errors.New("too many ids in request")
	}

	ids := ints2strings(categoryIDs)
	link := CatalogCategoriesURL + "/" + strings.Join(ids, ",")

	resp, err := tcg.Get(ctx, link)
	if err != nil {
		return nil, err
	}

	var out []Category
	err = json.Unmarshal(resp.Results, &out)
	if err != nil {
		return nil, err
	}

	return out, nil
}

func ints2strings(ids []int) []string {
	out := make([]string, 0, len(ids))
	for i := range ids {
		out = append(out, strconv.Itoa(ids[i]))
	}
	return out
}

// ProductPriceSet is the current pricing of one product, for one sub type
type ProductPriceSet struct {
	ProductID      int     `json:"productId"`
	LowPrice       float64 `json:"lowPrice"`
	MarketPrice    float64 `json:"marketPrice"`
	MidPrice       float64 `json:"midPrice"`
	HighPrice      float64 `json:"highPrice"`
	DirectLowPrice float64 `json:"directLowPrice"`
	SubTypeName    string  `json:"subTypeName"`
}

// GetMarketPricesByProducts returns the current pricing of the given
// products, at most MaxIDsInRequest of them per call
func (tcg *Client) GetMarketPricesByProducts(ctx context.Context, productIDs []int) ([]ProductPriceSet, error) {
	if len(productIDs) == 0 {
		return nil, errors.New("no ids in request")
	}
	if len(productIDs) > MaxIDsInRequest {
		return nil, errors.New("too many ids in request")
	}

	ids := ints2strings(productIDs)
	link := PricingProductURL + "/" + strings.Join(ids, ",")

	resp, err := tcg.Get(ctx, link)
	if err != nil {
		return nil, err
	}

	var out []ProductPriceSet
	err = json.Unmarshal(resp.Results, &out)
	if err != nil {
		return nil, err
	}

	return out, nil
}

// SKUPriceSet is the current pricing of one sku
type SKUPriceSet struct {
	SKUID              int     `json:"skuId"`
	LowPrice           float64 `json:"lowPrice"`
	LowestShipping     float64 `json:"lowestShipping"`
	LowestListingPrice float64 `json:"lowestListingPrice"`
	MarketPrice        float64 `json:"marketPrice"`
	DirectLowPrice     float64 `json:"directLowPrice"`
}

// GetMarketPricesBySKUs returns the current pricing of the given skus, at
// most MaxIDsInRequest of them per call
func (tcg *Client) GetMarketPricesBySKUs(ctx context.Context, skuIDs []int) ([]SKUPriceSet, error) {
	if len(skuIDs) == 0 {
		return nil, errors.New("no ids in request")
	}
	if len(skuIDs) > MaxIDsInRequest {
		return nil, errors.New("too many ids in request")
	}

	ids := ints2strings(skuIDs)
	link := PricingSKUURL + "/" + strings.Join(ids, ",")

	resp, err := tcg.Get(ctx, link)
	if err != nil {
		return nil, err
	}

	var out []SKUPriceSet
	err = json.Unmarshal(resp.Results, &out)
	if err != nil {
		return nil, err
	}

	return out, nil
}

// CatalogDump is the envelope cmd/tcgdumper writes for a category. Naming it
// here keeps the program that writes a dump and the programs that read one on
// a single definition of the format, rather than each carrying its own.
type CatalogDump struct {
	Category   Category    `json:"category"`
	Conditions []Condition `json:"conditions"`
	Languages  []Language  `json:"languages"`
	Printings  []Printing  `json:"printings"`
	Rarities   []Rarity    `json:"rarities"`
	Groups     []Group     `json:"groups"`
	Products   []Product   `json:"products"`
}

// Extended reads the extendedData entry a product carries under name, or ""
// when it carries none. The catalog files a card's collector number, rarity
// and the rest there rather than as fields of their own.
func (p Product) Extended(name string) string {
	for _, e := range p.ExtendedData {
		if e.Name == name {
			return e.Value
		}
	}
	return ""
}

// ReleaseDate is the day the group was published, without the time of day
func (g Group) ReleaseDate() string {
	return strings.SplitN(g.PublishedOn, "T", 2)[0]
}

// PrintingNames maps each product to the distinct printing names its skus
// carry, ordered as the dump lists the category's printings. A printing the
// dump does not list for a product is one that product is not sold in.
func (d *CatalogDump) PrintingNames() map[int][]string {
	name := map[int]string{}
	rank := map[string]int{}
	for i, printing := range d.Printings {
		name[printing.PrintingID] = printing.Name
		rank[printing.Name] = i
	}
	out := map[int][]string{}
	for _, product := range d.Products {
		var names []string
		for _, sku := range product.Skus {
			n := name[sku.PrintingID]
			if n == "" || slices.Contains(names, n) {
				continue
			}
			names = append(names, n)
		}
		slices.SortFunc(names, func(a, b string) int { return rank[a] - rank[b] })
		out[product.ProductID] = names
	}
	return out
}
