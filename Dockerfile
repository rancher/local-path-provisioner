# syntax=docker/dockerfile:1.29.0

FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine AS base

ARG TARGETARCH

ENV ARCH=${TARGETARCH}
ENV GOFLAGS=-mod=vendor
ENV KIND_VERSION=v0.32.0
ENV KUBECTL_VERSION=v1.35.1
ENV KUSTOMIZE_VERSION=v5.5.0
ENV HELM_VERSION=v3.22.2
ENV GOLANGCI_LINT_VERSION=v2.16.0

RUN apk add --no-cache \
    bash \
    ca-certificates \
    curl \
    docker \
    file \
    gcc \
    git \
    jq \
    less \
    make \
    musl-dev \
    vim \
    wget

RUN if [ "${ARCH}" = "amd64" ] || [ "${ARCH}" = "arm64" ]; then \
    curl -fsSL "https://kind.sigs.k8s.io/dl/${KIND_VERSION}/kind-linux-${ARCH}" -o /usr/local/bin/kind && \
    chmod +x /usr/local/bin/kind && \
    curl -fsSL "https://dl.k8s.io/release/${KUBECTL_VERSION}/bin/linux/${ARCH}/kubectl" -o /usr/local/bin/kubectl && \
    chmod +x /usr/local/bin/kubectl && \
    curl -fsSL "https://github.com/kubernetes-sigs/kustomize/releases/download/kustomize%2F${KUSTOMIZE_VERSION}/kustomize_${KUSTOMIZE_VERSION}_linux_${ARCH}.tar.gz" | tar -xz -C /usr/local/bin && \
    curl -fsSL "https://get.helm.sh/helm-${HELM_VERSION}-linux-${ARCH}.tar.gz" | tar -xzo --strip-components=1 -C /usr/local/bin "linux-${ARCH}/helm"; \
    fi

# Download the release directly instead of using install.sh: its checksum lookup
# also matches the *.tar.gz.sbom.json entry and fails verification.
RUN GL_VER="${GOLANGCI_LINT_VERSION#v}" && \
    GL_PKG="golangci-lint-${GL_VER}-linux-${ARCH}" && \
    GL_URL="https://github.com/golangci/golangci-lint/releases/download/${GOLANGCI_LINT_VERSION}" && \
    cd /tmp && \
    curl -fsSL -O "${GL_URL}/${GL_PKG}.tar.gz" && \
    curl -fsSL "${GL_URL}/golangci-lint-${GL_VER}-checksums.txt" | grep " ${GL_PKG}.tar.gz\$" | sha256sum -c - && \
    tar -xzf "${GL_PKG}.tar.gz" && \
    install -m 0755 "${GL_PKG}/golangci-lint" "$(go env GOPATH)/bin/golangci-lint" && \
    rm -rf "${GL_PKG}" "${GL_PKG}.tar.gz"

WORKDIR /go/src/github.com/rancher/local-path-provisioner
COPY . .

FROM base AS build
RUN ./scripts/build

FROM build AS test
# The chart tests skip without helm, which is only installed for these architectures.
# Fail there instead, so a missing helm does not hide them.
RUN if [ "${ARCH}" = "amd64" ] || [ "${ARCH}" = "arm64" ]; then HELM_REQUIRED=1 ./scripts/test; else ./scripts/test; fi

FROM test AS validate
RUN ./scripts/validate && touch /validate.done

FROM scratch AS binary
COPY --from=build /go/src/github.com/rancher/local-path-provisioner/bin/ /

FROM scratch AS ci-binary
COPY --from=validate /go/src/github.com/rancher/local-path-provisioner/bin/ /

FROM scratch AS ci-artifacts
COPY --from=validate /go/src/github.com/rancher/local-path-provisioner/bin/ /bin/
COPY --from=validate /validate.done /validate.done
