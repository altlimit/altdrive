.PHONY: test frontend build-headless build-desktop cross-build clean

test:
	go test -tags headless -race -v ./...

frontend:
	cd frontend && npm install && npm run build

build-headless:
	CGO_ENABLED=0 go build -tags headless -o dist/altdrive-headless ./cmd/altdrive

build-desktop: frontend
	go get github.com/wailsapp/wails/v3@latest
	go build -o dist/altdrive ./cmd/altdrive

cross-build:
	CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -tags headless -o dist/altdrive-headless-linux-amd64 ./cmd/altdrive
	CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -tags headless -o dist/altdrive-headless-darwin-arm64 ./cmd/altdrive
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -tags headless -o dist/altdrive-headless-windows-amd64.exe ./cmd/altdrive

clean:
	rm -rf dist internal/ui/dist
