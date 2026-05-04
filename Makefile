# pfsense-meshview Makefile
#
# Common targets:
#   make build          local build for current OS
#   make freebsd        cross-compile for FreeBSD/amd64 (pfSense)
#   make linux          cross-compile for Linux/amd64 (Z840 testing)
#   make tarball        build freebsd binary + bundle release tarball
#   make clean

VERSION    := 0.4.1
BIN        := meshview
PKG        := github.com/gianrisa/pfsense-meshview
LDFLAGS    := -s -w -X main.Version=$(VERSION)
GOFLAGS    := -trimpath
DIST       := dist
BUNDLE     := pfsense-meshview-$(VERSION)

.PHONY: build freebsd linux test clean tarball fmt vet

build:
	go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/meshview

freebsd:
	mkdir -p $(DIST)/freebsd-amd64/bin
	GOOS=freebsd GOARCH=amd64 CGO_ENABLED=0 \
	    go build $(GOFLAGS) -ldflags "$(LDFLAGS)" \
	    -o $(DIST)/freebsd-amd64/bin/$(BIN) ./cmd/meshview

linux:
	mkdir -p $(DIST)/linux-amd64/bin
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 \
	    go build $(GOFLAGS) -ldflags "$(LDFLAGS)" \
	    -o $(DIST)/linux-amd64/bin/$(BIN) ./cmd/meshview

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -w .

tarball: freebsd
	rm -rf $(DIST)/$(BUNDLE)
	mkdir -p $(DIST)/$(BUNDLE)/bin
	cp    $(DIST)/freebsd-amd64/bin/$(BIN) $(DIST)/$(BUNDLE)/bin/
	cp -r widget    $(DIST)/$(BUNDLE)/
	cp -r rc        $(DIST)/$(BUNDLE)/
	cp -r scripts   $(DIST)/$(BUNDLE)/
	cp    README.md $(DIST)/$(BUNDLE)/ 2>/dev/null || true
	cp    LICENSE   $(DIST)/$(BUNDLE)/ 2>/dev/null || true
	chmod +x $(DIST)/$(BUNDLE)/scripts/install.sh
	chmod +x $(DIST)/$(BUNDLE)/scripts/uninstall.sh
	chmod +x $(DIST)/$(BUNDLE)/rc/meshview
	cd $(DIST) && tar czf $(BUNDLE).tar.gz $(BUNDLE)
	@echo
	@echo "==> $(DIST)/$(BUNDLE).tar.gz"
	@ls -lh $(DIST)/$(BUNDLE).tar.gz

clean:
	rm -rf $(BIN) $(DIST)
