.PHONY: build test install

build:
	go build -o subconscious .

test:
	go vet ./...
	go test ./...

install:
	mkdir -p "$(HOME)/.local/bin"
	go build -o "$(HOME)/.local/bin/subconscious" .
