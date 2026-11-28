# https://hub.docker.com/r/microsoft/devcontainers-go
ARG BASE_IMAGE=mcr.microsoft.com/devcontainers/go:1.27-trixie
FROM ${BASE_IMAGE}

RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        qemu-system-x86 \
        qemu-utils \
        make \
        procps \
        iproute2 \
        ca-certificates \
        virt-viewer \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /workspaces/hyve