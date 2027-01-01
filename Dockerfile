# 面板镜像：前端打包进 Go 程序，最终只有一个静态文件。数据在 /data/flux.db
FROM node:20.19.0 AS web
WORKDIR /web
COPY vite-frontend/package.json vite-frontend/package-lock.json ./
RUN npm ci --no-audit --no-fund --loglevel=error
COPY vite-frontend .
RUN npm run build

FROM golang:1.23.4 AS build
WORKDIR /src
COPY backend/go.mod backend/go.sum ./
RUN go mod download
COPY backend .
COPY --from=web /web/dist ./web
RUN CGO_ENABLED=0 go build -trimpath -ldflags '-s -w' -o /flux .

FROM scratch
COPY --from=build /flux /flux
ENV FLUX_DB=/data/flux.db TZ=Asia/Shanghai
VOLUME /data
EXPOSE 6365
ENTRYPOINT ["/flux"]
