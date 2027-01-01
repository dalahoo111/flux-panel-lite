#!/bin/sh
# 构建前端到 ../backend/web，由 Go 程序打包进去。在 node:20 里跑：
# docker run --rm -v "$PWD":/src -w /src/vite-frontend node:20.19.0 ./build.sh
cd "$(dirname "$0")" && npm ci --no-audit --no-fund && npm run build || exit 1
find ../backend/web -mindepth 1 ! -name .gitkeep -delete
cp -r dist/. ../backend/web/ && rm -rf dist
