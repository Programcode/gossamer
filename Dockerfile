FROM debian:trixie AS build
RUN apt-get update && apt-get install -y --no-install-recommends git ca-certificates curl cmake ninja-build nasm g++ pkg-config perl ffmpeg
COPY --from=golang:1.26-trixie /usr/local/go /usr/local/go
ENV PATH=/usr/local/go/bin:$PATH
WORKDIR /src
COPY native native
RUN JOBS=$(nproc) native/build-deps.sh && rm -rf native/src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN go build -trimpath -ldflags="-s -w -X main.version=$VERSION" -o /gossamer .
# Licences of everything linked into the binary.
RUN mkdir /licenses && cp native/out/licenses/* LICENSE /licenses/ && go list -deps -f '{{with .Module}}{{.Path}} {{.Dir}}{{end}}' . | sort -u | while read -r m d; do \
      for f in "$d"/LICENSE* "$d"/COPYING*; do [ -f "$f" ] && cp "$f" "/licenses/$(echo "$m" | tr / _)-$(basename "$f")"; done; done; true

FROM build AS test
RUN test -z "$(gofmt -l *.go)" && go vet ./... && go test ./...

FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends ffmpeg ca-certificates && rm -rf /var/lib/apt/lists/* && install -d -o 1000 -g 1000 -m 700 /data
COPY --from=build /gossamer /usr/local/bin/gossamer
COPY --from=build /licenses /usr/share/doc/gossamer
USER 1000:1000
VOLUME /data
EXPOSE 51820/udp 8088
# Publish the dashboard to this machine only: -p 127.0.0.1:8088:8088
CMD ["gossamer", "-data", "/data", "-dashboard", "0.0.0.0:8088"]
