# syntax=docker/dockerfile:1

# ---- Build: a static binary (SQLCipher is C code, so CGO is on) ----
ARG GO_VERSION=1.24
FROM golang:${GO_VERSION}-alpine AS build
RUN apk add --no-cache gcc musl-dev
# musl 1.2.4+ hides pread64/pwrite64/off64_t unless this is defined, and the
# vendored SQLCipher C code uses them. glibc builds don't need it.
ENV CGO_CFLAGS="-D_LARGEFILE64_SOURCE"
WORKDIR /src
COPY . .
# Lint first: go vet, plus the rule that every function has a doc comment.
RUN go vet ./... && go run ./tools/doccheck
ARG VERSION=dev
RUN CGO_ENABLED=1 go build -trimpath \
      -tags "netgo osusergo sqlite_omit_load_extension" \
      -ldflags "-s -w -linkmode external -extldflags -static -X main.version=${VERSION}" \
      -o /out/reveille ./cmd/reveille

# ---- MAC vendor list (optional; vendors are blank without it) ----
FROM alpine:3 AS oui
ARG OUI_URL=https://standards-oui.ieee.org/oui/oui.csv
RUN wget -q -U "reveille-build" -O /oui.csv "$OUI_URL" || : > /oui.csv

# ---- Run: no shell, no package manager, just the binary ----
FROM gcr.io/distroless/static-debian12
COPY --from=build /out/reveille /app/reveille
COPY --from=oui /oui.csv /app/oui.csv
# The app starts as root only long enough to open its ping socket and hand
# /data to PUID:PGID, then switches to that user. 568 is TrueNAS's "apps" user.
ENV DATA_DIR=/data HTTP_PORT=8085 PUID=568 PGID=568
# No VOLUME line on purpose: /data must be a bind mount you choose, so an
# upgrade can never leave the database in an anonymous volume.
EXPOSE 8085
HEALTHCHECK --interval=30s --timeout=5s --start-period=30s --retries=3 CMD ["/app/reveille", "healthcheck"]
ENTRYPOINT ["/app/reveille"]
