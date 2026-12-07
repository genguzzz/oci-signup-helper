package browser

// Catalog lookups the driver needs (backend/catalog.py), backed by internal/catalog. Site
// endpoints come from internal/config (backend/targets.py).

import "github.com/genguzzz/oci-signup-helper/internal/catalog"

// CardBrand is one catalog.CardBrands entry.
type CardBrand struct{ Code, Label, Selector string }

// cardBrand looks up catalog.CardBrands[key].
func cardBrand(key string) (CardBrand, bool) {
	b, ok := catalog.CardBrands[key]
	if !ok {
		return CardBrand{}, false
	}
	return CardBrand{b["code"], b["label"], b["selector"]}, true
}

// DefaultCountryDefaults is catalog.CountryDefaults as (locale, timezone).
func DefaultCountryDefaults(country string) (locale, timezone string) {
	d := catalog.CountryDefaults(country)
	return d["locale"], d["timezone"]
}

// DefaultRegionSearchQuery is catalog.RegionSearchQuery.
func DefaultRegionSearchQuery(region string) string { return catalog.RegionSearchQuery(region) }
