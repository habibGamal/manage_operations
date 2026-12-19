# turbo-agent build. Run from the agent/ directory.
VERSION ?= 0.3.0
LDFLAGS := -s -w -X main.version=$(VERSION)
NAME    := turbo-agent-$(VERSION)-linux-amd64

.PHONY: build test vet dist clean

# Local binary for the host (development).
build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/turbo-agent .

vet:
	go vet ./...

test: vet
	go test -count=1 ./...

# Static release binary + checksum for the shop VMs (Alpine, x86_64).
dist:
	mkdir -p dist
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/$(NAME) .
	cd dist && sha256sum $(NAME) > $(NAME).sha256
	@cat dist/$(NAME).sha256

clean:
	rm -rf bin dist
