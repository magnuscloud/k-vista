# syntax=docker/dockerfile:1

# ---- UI ----------------------------------------------------------------------
FROM node:22-alpine AS ui
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

# ---- Engine ------------------------------------------------------------------
FROM golang:1.27-alpine AS build
# The version comes from internal/version/version.go; this adds the commit.
ARG COMMIT=none
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=ui /src/web/dist ./web/dist
RUN CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X github.com/magnuscloud/k-vista/internal/version.Commit=${COMMIT}" \
    -o /out/kvista ./cmd/kvista

# ---- Runtime -----------------------------------------------------------------
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/kvista /usr/local/bin/kvista
# Tells K-Vista it runs in a container: no Quit, and Update explains how
# to deploy a newer image instead.
ENV KVISTA_RUNTIME=container
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/kvista"]
CMD ["serve", "--addr", "0.0.0.0:8080"]
