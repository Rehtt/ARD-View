export CGO_ENABLED := 0

.PHONY: test lint build-windows build build-probe package ffmpeg

test:
	go test ./...

lint:
	go vet ./...
	golangci-lint run ./...

build-windows:
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -ldflags "-H=windowsgui" -o build/ard.exe ./cmd/ard

build:
	go build -o build/ard ./cmd/ard

build-probe:
	GOOS=linux GOARCH=amd64 go build -o build/ardprobe ./tools/ardprobe
	GOOS=windows GOARCH=amd64 go build -o build/ardprobe.exe ./tools/ardprobe

package:
	go tool mygo build -platform windows/amd64 -skip-installer -o build/package

ffmpeg:
	bash tools/ffmpeg/build.sh
