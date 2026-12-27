FROM node:22-alpine AS web-build

WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM golang:1.25-alpine AS go-build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . ./
COPY --from=web-build /src/backend/web/dist ./backend/web/dist
RUN CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/drivedeck ./backend/cmd/server

FROM alpine:3.22

RUN apk add --no-cache ca-certificates && \
    addgroup -S drivedeck && adduser -S -G drivedeck drivedeck && \
    mkdir -p /data && chown drivedeck:drivedeck /data

COPY --from=go-build /out/drivedeck /usr/local/bin/drivedeck

ENV DRIVEDECK_LISTEN_ADDR=0.0.0.0:8080
EXPOSE 8080
VOLUME ["/data"]
USER drivedeck
ENTRYPOINT ["/usr/local/bin/drivedeck"]
