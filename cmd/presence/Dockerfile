# Build
FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
RUN CGO_ENABLED=0 go build -o /out/presence ./cmd/presence

# Run
FROM gcr.io/distroless/static-debian12
COPY --from=build /out/presence /presence
EXPOSE 8084
ENTRYPOINT ["/presence"]
