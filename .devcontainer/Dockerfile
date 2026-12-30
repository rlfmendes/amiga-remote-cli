# Everything for `go run ./tools/ci all`: Go, the Amiga cross compiler,
# amitools, and an emulated Amiga. All of it exists for Intel and ARM, so it
# also runs at full speed on a Mac with Apple silicon.
FROM golang:1.27.5 AS go

FROM python:3.14-slim AS amitools
RUN pip install --no-cache-dir --no-compile --target /opt/amitools amitools==0.11.0

# Keep this the same as IMAGE in amiga/build.sh.
FROM amigadev/crosstools:m68k-amigaos@sha256:99ae9b90163ed546feea162f4037b972be8db8617c3ef0c26ca277f35fc4be82 AS cross

# The cross compiler needs glibc 2.42 or later.
FROM ubuntu:26.04
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      ca-certificates fs-uae git libgl1-mesa-dri openssh-client python3 xvfb \
 && rm -rf /var/lib/apt/lists/*
COPY --from=go /usr/local/go /usr/local/go
COPY --from=cross /opt/m68k-amigaos /opt/m68k-amigaos
COPY --from=amitools /opt/amitools /opt/amitools
RUN printf '#!/bin/sh\nPYTHONPATH=/opt/amitools exec python3 -m amitools.tools.xdftool "$@"\n' > /usr/local/bin/xdftool \
 && chmod +x /usr/local/bin/xdftool \
 && git config --system --add safe.directory '*'
# CROSS=1 makes amiga/build.sh use the compiler in here instead of Docker.
ENV PATH=/home/ubuntu/go/bin:/usr/local/go/bin:$PATH:/opt/m68k-amigaos/bin CROSS=1
USER ubuntu
