BINDIR := bin

.PHONY: build clean

build:
	mkdir -p $(BINDIR)
	go build -o $(BINDIR)/hyve ./cmd/hyve
	# Without cgo, hyved can clear ambient capabilities on all threads
	# (see cmd/hyved/caps_linux.go).
	CGO_ENABLED=0 go build -o $(BINDIR)/hyved ./cmd/hyved

clean:
	rm -rf $(BINDIR)