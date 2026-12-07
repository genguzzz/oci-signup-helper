# Go build of the panel. The tags link sing-box with QUIC (Hysteria2, TUIC) and uTLS
# (REALITY, client fingerprints); keep them in sync with proxypool.BuildTags.
GO      ?= go
TAGS    ?= with_quic,with_utls
VERSION ?= dev
LDFLAGS ?= -s -w -X github.com/genguzzz/oci-signup-helper/internal/version.Stamped=$(VERSION)

.PHONY: build vet test
build:
	$(GO) build -trimpath -tags "$(TAGS)" -ldflags "$(LDFLAGS)" -o bin/oci-signup-helper ./cmd/oci-signup-helper
vet:
	$(GO) vet -tags "$(TAGS)" ./...
test:
	$(GO) test -tags "$(TAGS)" ./...
