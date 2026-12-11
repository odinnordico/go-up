# The image that build-msi.sh builds the .msi in: wixl, which compiles WiX sources under the
# LGPL, and msitools, which inspects the result, on Debian 13 (trixie). The base is pinned by the
# digest of its multi-architecture index, which Dependabot updates. The tools are pinned by the
# version that apt installs; 0.105 is the first with <Environment>, which adds the folder to
# PATH. When Debian replaces that version, the build fails here: take the new one from
# `apt-cache policy wixl`.
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0

ARG MSITOOLS_VERSION=0.106+repack-1
RUN apt-get update \
 && apt-get install -y --no-install-recommends wixl=${MSITOOLS_VERSION} wixl-data=${MSITOOLS_VERSION} msitools=${MSITOOLS_VERSION} \
 && rm -rf /var/lib/apt/lists/*
