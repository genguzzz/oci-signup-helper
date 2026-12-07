package browser

// Site endpoints and page markers from the environment (backend/targets.py) and the catalog
// lookups the driver needs (backend/catalog.py).
// TODO(port): switch to internal/config and internal/catalog once the platform half is merged;
// the hooks on ManagerOptions already let the engine supply the full catalog.

import (
	"os"
	"regexp"
	"strings"
)

func envOr(name, def string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return def
}

// SitePageURL is SITE_PAGE_URL, always ending in "/".
func SitePageURL() string {
	raw := envOr("SITE_PAGE_URL", "https://signup.oraclecloud.com/")
	if strings.HasSuffix(raw, "/") {
		return raw
	}
	return raw + "/"
}

// SiteLinkHost is SITE_LINK_HOST (lower case).
func SiteLinkHost() string { return strings.ToLower(envOr("SITE_LINK_HOST", "oraclecloud.com")) }

// SiteMailFrom is SITE_MAIL_FROM.
func SiteMailFrom() string { return envOr("SITE_MAIL_FROM", "oracle") }

// SiteDoneHost is SITE_DONE_HOST (lower case).
func SiteDoneHost() string { return strings.ToLower(envOr("SITE_DONE_HOST", "cloud.oracle.com")) }

// SitePaymentHost is the payment dialog iframe host (lower case).
func SitePaymentHost() string { return strings.ToLower(envOr("SITE_PAYMENT_HOST", "shop.oracle.com")) }

// SiteAgreementLabel is SITE_AGREEMENT_LABEL.
func SiteAgreementLabel() string {
	return envOr("SITE_AGREEMENT_LABEL", "Oracle Cloud Services Agreement")
}

// SiteWelcomeMarker is SITE_WELCOME_MARKER (lower case).
func SiteWelcomeMarker() string {
	return strings.ToLower(envOr("SITE_WELCOME_MARKER", "welcome to oracle cloud"))
}

// CardBrand is one catalog.CARD_BRANDS entry.
type CardBrand struct{ Code, Label, Selector string }

// CardBrands is catalog.CARD_BRANDS.
var CardBrands = map[string]CardBrand{
	"visa":       {"001", "Visa", "#card_type_001"},
	"mastercard": {"002", "Mastercard", "#card_type_002"},
	"amex":       {"003", "American Express", "#card_type_003"},
	"discover":   {"004", "Discover", "#card_type_004"},
}

// DefaultCountryDefaults is catalog.country_defaults' fallback for an unknown country. The
// engine passes the full lookup through ManagerOptions.CountryDefaults.
func DefaultCountryDefaults(string) (locale, timezone string) { return "en-US", "America/Denver" }

var parenRE = regexp.MustCompile(`\(([^)]+)\)`)

// DefaultRegionSearchQuery is catalog.region_search_query without the HOME_REGIONS table: the
// text in parentheses, or the whole name. The engine passes the full lookup through
// ManagerOptions.RegionSearchQuery.
func DefaultRegionSearchQuery(region string) string {
	target := strings.TrimSpace(region)
	if target == "" {
		return "San Jose"
	}
	if m := parenRE.FindStringSubmatch(target); m != nil {
		return strings.TrimSpace(m[1])
	}
	return target
}
