FROM debian:12-slim
RUN apt-get update -qq && apt-get install -y -qq --no-install-recommends iproute2 python3 procps >/dev/null
COPY echo.py /echo.py
WORKDIR /etc/gost
CMD ["sleep", "infinity"]
