package config

import (
	"os"
	"strings"
)

// Site endpoints loaded from the environment (backend/targets.py).

func targetEnv(name, def string) string {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return def
	}
	return raw
}

func SitePageURL() string {
	raw := targetEnv("SITE_PAGE_URL", "https://signup.oraclecloud.com/")
	if strings.HasSuffix(raw, "/") {
		return raw
	}
	return raw + "/"
}

func SiteLinkHost() string { return strings.ToLower(targetEnv("SITE_LINK_HOST", "oraclecloud.com")) }
func SiteMailFrom() string { return targetEnv("SITE_MAIL_FROM", "oracle") }
func SiteDoneHost() string { return strings.ToLower(targetEnv("SITE_DONE_HOST", "cloud.oracle.com")) }

// SitePaymentHost is the host of the payment dialog iframe.
func SitePaymentHost() string {
	return strings.ToLower(targetEnv("SITE_PAYMENT_HOST", "shop.oracle.com"))
}
func SiteAgreementLabel() string {
	return targetEnv("SITE_AGREEMENT_LABEL", "Oracle Cloud Services Agreement")
}
func SiteWelcomeMarker() string {
	return strings.ToLower(targetEnv("SITE_WELCOME_MARKER", "welcome to oracle cloud"))
}
