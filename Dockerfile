FROM golang:1.22-alpine AS builder
LABEL maintainer="szdyg <szdyg@outlook.com>"

WORKDIR /usr/src/app

ARG GOPROXY=https://goproxy.cn,direct

RUN apk add --no-cache ca-certificates tzdata
COPY ./go.mod ./
COPY ./go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -ldflags "-s -w" -o server


FROM scratch AS runner

COPY --from=builder /usr/share/zoneinfo/Asia/Shanghai /etc/localtime
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=builder /usr/src/app/server /opt/app/

ENV PDB_DIR=/pdb
ENV PDB_SERVER=https://msdl.microsoft.com/download/symbols
ENV SERVER_PORT=0.0.0.0:9000
ENV PDB_CACHE_MAX_SIZE=0
ENV PDB_CACHE_CLEAN_INTERVAL=

EXPOSE 9000

CMD ["/opt/app/server"]
