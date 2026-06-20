FROM golang:1.21-alpine AS builder

RUN apk add --no-cache git

WORKDIR /app
COPY go.mod ./
# Generate go.sum and download all dependencies
RUN go mod tidy && go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -mod=mod -o admin-panel .

FROM alpine:3.18

# Install mysql client tools (mysqldump for backup, mysql for restore)
RUN apk add --no-cache mysql-client tzdata ca-certificates

WORKDIR /app
COPY --from=builder /app/admin-panel .
COPY templates/ ./templates/

RUN mkdir -p ./dbBackup

EXPOSE 8080

CMD ["./admin-panel"]
