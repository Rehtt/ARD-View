export CGO_ENABLED := 0

.PHONY: test lint build-windows build

test:
	go test ./...

lint:
	go vet ./...
	golangci-lint run ./...

build-windows:
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -ldflags "-H=windowsgui" -o build/ard.exe ./cmd/ard

build:
	go build -o build/ard ./cmd/ard
