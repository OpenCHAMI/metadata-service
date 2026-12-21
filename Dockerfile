# SPDX-FileCopyrightText: © 2025 OpenCHAMI a Series of LF Projects, LLC
#
# SPDX-License-Identifier: MIT

FROM alpine:3

RUN set -ex \
    && apk update \
    && rm -rf /var/cache/apk/*  \
    && rm -rf /tmp/*

WORKDIR /app

ARG TARGETPLATFORM

# With GoReleaser dockers_v2, binaries are available under $TARGETPLATFORM/.
COPY $TARGETPLATFORM/metadata-server /usr/local/bin/metadata-server
COPY $TARGETPLATFORM/metadata-client /usr/local/bin/metadata-client

# nonroot of previous gcr.io/distroless/static-debian12
USER 65532:65532
EXPOSE 8080 9090

ENTRYPOINT ["/usr/local/bin/metadata-server"]
CMD ["serve"]
