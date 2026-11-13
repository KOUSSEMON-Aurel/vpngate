FROM oven/bun:1.4.4

RUN apt-get update \
    && apt-get install -y --no-install-recommends openvpn curl iproute2 ca-certificates \
    && rm -rf /var/lib/apt/lists/*

COPY probe.ts /probe.ts
COPY probe_body.json /probe_body.json

CMD ["bun", "/probe.ts"]
