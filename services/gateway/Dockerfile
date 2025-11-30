# Stage 1: Build
FROM golang:alpine AS builder
WORKDIR /app
COPY . .
RUN go mod tidy
RUN CGO_ENABLED=0 GOOS=linux go build -o gateway .

# Stage 2: Run
FROM alpine:latest
WORKDIR /root/
COPY --from=builder /app/gateway .
CMD ["./gateway"]
