ADDON := shelly-updater
PORT  ?= 8077
DATA  ?= $(CURDIR)/.dev/data
BIN   := $(CURDIR)/.dev/shelly-updater
IMAGE ?= shelly-updater:dev

.PHONY: dev build test vet docker docker-run clean

## dev: build and run locally. UI at http://localhost:$(PORT)/ (no Ingress guard).
dev: build
	@mkdir -p $(DATA)
	UI_ALLOW_ALL=1 DATA_DIR=$(DATA) PORT=$(PORT) $(BIN)

build:
	cd $(ADDON) && go build -o $(BIN) .

test:
	cd $(ADDON) && go vet ./... && go test -race ./...

## docker: build the add-on image like Home Assistant does.
docker:
	docker build -t $(IMAGE) $(ADDON)

## docker-run: run the image with host network, like the add-on.
docker-run: docker
	@mkdir -p $(DATA)
	docker run --rm -it --network host -e UI_ALLOW_ALL=1 -e PORT=$(PORT) -v $(DATA):/data $(IMAGE)

clean:
	rm -rf $(CURDIR)/.dev
