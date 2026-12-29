FROM golang:1.23-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /out/lafakingd ./cmd/lafakingd

FROM alpine:3.20
RUN adduser -D -u 10001 lafa && mkdir -p /data && chown lafa /data
COPY --from=build /out/lafakingd /usr/local/bin/lafakingd
COPY web /web
USER lafa
ENV LAFACING_ADDR=":8080" LAFACING_DATA_ROOT="/data" LAFACING_WEB_DIR="/web"
EXPOSE 8080
ENTRYPOINT ["lafakingd"]
