# Build
FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
RUN CGO_ENABLED=0 go build -o /out/game ./cmd/game

# Run
FROM gcr.io/distroless/static-debian12
COPY --from=build /out/game /game
EXPOSE 8082
ENTRYPOINT ["/game"]
