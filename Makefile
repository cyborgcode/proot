BINARY  := phoned
LDFLAGS := -s -w

.PHONY: build run test vet cross demo clean

build:
	go build -ldflags "$(LDFLAGS)" -o $(BINARY) .

run: build
	./$(BINARY) serve

vet:
	go vet ./...
	gofmt -l . | (! grep .)

# Runs real apps in a tmux server of its own, so tmux has to be installed.
test:
	go test ./...

# Static binaries for the targets that matter: Android/proot phones are
# arm64, most VPSes are amd64.
cross:
	rm -rf dist && mkdir dist
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -ldflags "$(LDFLAGS)" -o dist/$(BINARY)-linux-arm64 .
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o dist/$(BINARY)-linux-amd64 .
	CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 go build -ldflags "$(LDFLAGS)" -o dist/$(BINARY)-linux-armv7 .
	cd dist && sha256sum $(BINARY)-linux-* > checksums.txt
	sed -n 's/^\tversion *= "\(.*\)"$$/\1/p' main.go | grep . > dist/version.txt

# The public demo, to look at locally: make demo && python3 -m http.server -d dist/demo
demo:
	rm -rf dist/demo
	scripts/build-demo.sh dist/demo

clean:
	rm -rf $(BINARY) dist
