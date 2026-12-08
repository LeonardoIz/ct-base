VARIANT ?= alpine
VARIANTS := scratch distroless alpine debian
LDFLAGS := -s -w -X github.com/LeonardoIz/ct-base/ctinit.Version=$(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

.PHONY: test lint build e2e e2e-all clean

test: lint
	go test -race ./...

lint:
	go vet ./...
	go tool staticcheck ./...
	test -z "$$(gofmt -l .)" || { gofmt -l .; exit 1; }

build:
	CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o dist/ct-init ./cmd/ct-init

e2e:
	docker buildx build --target e2e --build-arg BASE=ct-base-$(VARIANT) -t ct-base-e2e:$(VARIANT) --load .
	test/e2e/run.sh ct-base-e2e:$(VARIANT)

e2e-all:
	@for v in $(VARIANTS); do $(MAKE) --no-print-directory e2e VARIANT=$$v || exit 1; done

clean:
	rm -rf dist
