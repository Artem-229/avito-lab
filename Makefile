-include .env
export

OPENAPI_SPEC  := contracts/openapi/trip-service.openapi.yaml
GEN_DIR       := internal/generated
OPERATION_IDS := createTrip,getTrip,finishTrip,health,ready,createTripPosition,listTripPositions
GOOSE         := go tool goose -dir migrations
IMAGE         := trip-service:local
GOLANGCI_LINT ?= $(or $(wildcard bin/golangci-lint.exe bin/golangci-lint),golangci-lint)
PROTOC         ?= protoc
PROTO_ROOT     := contracts/proto
PROTO_FILES    := $(PROTO_ROOT)/trip/v1/trip_service.proto $(PROTO_ROOT)/push/v1/push.proto
PUSH_GO_IMPORT := github.com/Artem-229/avito-lab/internal/generated/push/v1
EXE_SUFFIX     := $(if $(filter Windows_NT,$(OS)),.exe)
DOCKER_DB_URL := $(subst 127.0.0.1,host.docker.internal,$(subst localhost,host.docker.internal,$(DATABASE_URL)))
DOCKER_PUSH_ADDR := $(subst 127.0.0.1,host.docker.internal,$(subst localhost,host.docker.internal,$(PUSH_GRPC_ADDR)))
DOCKER_BROKERS := $(subst 127.0.0.1,host.docker.internal,$(subst localhost,host.docker.internal,$(BROKER_BROKERS)))

.PHONY: generate run build test test-integration migrate migrate-up migrate-down migrate-create docker-build docker-run lint

generate:
	go tool oapi-codegen \
		-generate types,chi-server,spec \
		-package api \
		-include-operation-ids $(OPERATION_IDS) \
		-o $(GEN_DIR)/api.gen.go \
		$(OPENAPI_SPEC)
	go build -o bin/protoc-gen-go$(EXE_SUFFIX) google.golang.org/protobuf/cmd/protoc-gen-go
	go build -o bin/protoc-gen-go-grpc$(EXE_SUFFIX) google.golang.org/grpc/cmd/protoc-gen-go-grpc
	$(PROTOC) -I $(PROTO_ROOT) \
		--plugin=protoc-gen-go=bin/protoc-gen-go$(EXE_SUFFIX) \
		--plugin=protoc-gen-go-grpc=bin/protoc-gen-go-grpc$(EXE_SUFFIX) \
		--go_out=$(GEN_DIR) --go_opt=paths=source_relative --go_opt=Mpush/v1/push.proto=$(PUSH_GO_IMPORT) \
		--go-grpc_out=$(GEN_DIR) --go-grpc_opt=paths=source_relative --go-grpc_opt=Mpush/v1/push.proto=$(PUSH_GO_IMPORT) \
		$(PROTO_FILES)
	go generate ./internal/...

lint:
	"$(GOLANGCI_LINT)" run

run:
	go run ./cmd/service

build:
	go build -o bin/trip-service ./cmd/service

test:
	go test -race -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out

test-integration:
	@test -n "$(TEST_DATABASE_URL)" || (echo "TEST_DATABASE_URL is required"; exit 1)
	$(GOOSE) postgres "$(TEST_DATABASE_URL)" up
	TEST_DATABASE_URL="$(TEST_DATABASE_URL)" go test -tags=integration -race ./internal/repository/... ./internal/infra/postgres/transaction/... ./internal/consumer/tripcommands/...

migrate: migrate-up

migrate-up:
	$(GOOSE) postgres "$(DATABASE_URL)" up

migrate-down:
	$(GOOSE) postgres "$(DATABASE_URL)" down

migrate-create:
	@test -n "$(name)" || (echo "usage: make migrate-create name=trips"; exit 1)
	$(GOOSE) -s create $(name) sql

docker-build:
	docker build -f deploy/Dockerfile -t $(IMAGE) .

docker-run:
	docker run --rm --env-file .env \
		-e DATABASE_URL="$(DOCKER_DB_URL)" \
		-e PUSH_GRPC_ADDR="$(DOCKER_PUSH_ADDR)" \
		-e BROKER_BROKERS="$(DOCKER_BROKERS)" \
		-e HTTP_ADDR=:8080 \
		-e GRPC_ADDR=:9091 \
		--add-host=host.docker.internal:host-gateway \
		-p 8080:8080 \
		-p 9091:9091 \
		$(IMAGE)
