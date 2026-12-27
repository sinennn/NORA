FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -o /nora .

FROM alpine:3
RUN apk add --no-cache ca-certificates && adduser -D nora && mkdir /data && chown nora /data
WORKDIR /app
COPY --from=build /nora /usr/local/bin/nora
COPY monitors.json ./
ENV STATE_FILE=/data/nora-state.json GIN_MODE=release
USER nora
VOLUME /data
ENTRYPOINT ["nora"]
