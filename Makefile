VERSION ?= dev
TAGS = netgo osusergo sqlite_omit_load_extension
IMAGE ?= davidshawcodes/travelersreveille

.PHONY: build test lint run docker docker-multiarch

build:
	CGO_ENABLED=1 go build -trimpath -tags "$(TAGS)" -ldflags "-s -w -X main.version=$(VERSION)" -o bin/reveille ./cmd/reveille

test:
	go test -race ./...

lint:
	go vet ./...
	go run ./tools/doccheck

run: build
	mkdir -p data
	DATA_DIR=./data ./bin/reveille

docker:
	docker build --build-arg VERSION=$(VERSION) -t $(IMAGE):$(VERSION) .

docker-multiarch:
	docker buildx build --platform linux/amd64,linux/arm64 --build-arg VERSION=$(VERSION) -t $(IMAGE):$(VERSION) --push .
