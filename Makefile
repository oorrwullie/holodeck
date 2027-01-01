.PHONY: test generate
test:
	go test -race ./...
	go vet ./...

# Requires protoc 37.1, protoc-gen-go v1.36.12 and protoc-gen-go-grpc v1.5.1.
generate:
	protoc --go_out=. --go_opt=paths=source_relative --go-grpc_out=. --go-grpc_opt=paths=source_relative api/holodeck/v1/holodeck.proto

.PHONY: test-deploy
test-deploy:
	python3 -B -m unittest discover -s deploy -p 'test_*.py'

.PHONY: test-site generate-site-tools
test-site:
	node --test integrations/chatgpt-site/worker.test.mjs internal/operatorauth/page.test.cjs

generate-site-tools:
	go run ./cmd/holodeck-mcp -print-site-tools > integrations/chatgpt-site/tools.json
