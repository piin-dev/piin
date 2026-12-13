# syntax=docker/dockerfile:1

FROM golang:1.26-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/piin .

FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=builder /out/piin /usr/local/bin/piin
ENV PIIN_ADDR=:8765 \
    PIIN_DATA=/data
VOLUME ["/data"]
EXPOSE 8765
ENTRYPOINT ["/usr/local/bin/piin"]
CMD ["serve"]
