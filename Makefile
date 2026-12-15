.PHONY: proto build-agent-arm64 build-agent-amd64 build-master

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
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -o bin/worker-agent-amd64 ./cmd/worker-agent

build-agent-arm64:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -ldflags="-s -w" -o bin/worker-agent-arm64 ./cmd/worker-agent