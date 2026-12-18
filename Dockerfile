FROM golang:1.26-alpine AS build

WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN go build -o /api .

FROM alpine:3.21
RUN apk add --no-cache ca-certificates
COPY templates /templates
COPY static /static
COPY --from=build /api /api
EXPOSE 9999

ENTRYPOINT ["/api"]

