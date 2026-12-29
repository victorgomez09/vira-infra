.PHONY: dev dev-control-plane setup-local local-up local-control-plane local-agent local-down proto build-agent-arm64 build-agent-amd64 build-master web-build

setup-local:
	bash ./scripts/setup-local.sh

local-up:
	bash ./scripts/local.sh up

local-control-plane:
	bash ./scripts/local.sh control-plane

local-agent:
	bash ./scripts/local.sh agent

local-down:
	bash ./scripts/local.sh down

dev:
	bash ./scripts/dev.sh

dev-control-plane:
	bash ./scripts/dev-control-plane.sh

web-build:
	npm ci --prefix web
	npm run build --prefix web

proto:
	rm -r pkg/pb
	mkdir -p pkg/pb
	protoc \
		--proto_path=proto \
		--go_out=pkg/pb --go_opt=paths=source_relative \
		--go-grpc_out=pkg/pb --go-grpc_opt=paths=source_relative \
		proto/cluster/v1/*.proto

build-master:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -o bin/control-plane ./cmd/control-plane

build-agent-amd64:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -o bin/worker-agent-amd64 ./cmd/agent

build-agent-arm64:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -ldflags="-s -w" -o bin/worker-agent-arm64 ./cmd/agent