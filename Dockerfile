FROM golang:1.25-alpine AS builder

WORKDIR /app

# Install dependencies
RUN apk add --no-cache git

# Copy plate-auth module first
COPY plate-auth/ ./plate-auth/

# Copy assure go mod files
COPY assure/go.mod assure/go.sum ./assure/
WORKDIR /app/assure
RUN go mod download

# Copy assure source code
COPY assure/ .

# Build the binary
RUN CGO_ENABLED=0 GOOS=linux go build -o assure .

# Final stage
FROM alpine:3.19

WORKDIR /app

# Install ca-certificates for HTTPS calls
RUN apk --no-cache add ca-certificates

# Copy binary from builder
COPY --from=builder /app/assure/assure .
COPY --from=builder /app/assure/config.yaml .
COPY --from=builder /app/assure/knowledge ./knowledge

# Expose port
EXPOSE 8085

# Run the service
CMD ["./assure", "serve"]
