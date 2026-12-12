.PHONY: all build test test-race vet clean

BIN_DIR := bin

all: build

build:
	@mkdir -p $(BIN_DIR)
	go build -o $(BIN_DIR)/ircd ./cmd/ircd
	go build -o $(BIN_DIR)/irc ./cmd/irc
	go build -o $(BIN_DIR)/irc-ssh ./cmd/irc-ssh

test:
	go test -count=1 ./...

test-race:
	go test -race -count=1 ./...

vet:
	go vet ./...

clean:
	rm -rf $(BIN_DIR) coverage.out
