# Build
FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
RUN CGO_ENABLED=0 go build -o /out/profile ./cmd/profile

# Run
FROM gcr.io/distroless/static-debian12
COPY --from=build /out/profile /profile
EXPOSE 8080
ENTRYPOINT ["/profile"]
