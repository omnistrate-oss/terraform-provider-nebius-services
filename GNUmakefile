default: fmt lint install generate

build:
	go build -v ./...

install: build
	go install -v ./...

lint:
	golangci-lint run

generate:
	cd tools; go generate ./...

fmt:
	gofmt -s -w -e .

# Unit tests run the provider against an in-memory fake of the Omnistrate API. They
# need the terraform CLI on the PATH.
test:
	go test -v -cover -timeout=10m ./...

# Acceptance tests create real clusters. They need NEBIUS_SERVICES_API_KEY and run
# one test at a time. Set TESTARGS to pick tests, for example TESTARGS='-run TestAccPostgres'.
testacc:
	TF_ACC=1 go test -v -cover -timeout 180m -p 1 -parallel 1 ./internal/provider/ $(TESTARGS)

.PHONY: fmt lint test testacc build install generate
