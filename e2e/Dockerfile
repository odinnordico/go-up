# The image of the end-to-end test (e2e_test.go), built for linux/amd64. The base is pinned by the
# digest of its multi-architecture index, which Dependabot updates. Nothing of a run is in it: the
# test mounts go-up, mockgodev and the certificates of the run when it starts the containers.
FROM debian:stable-slim@sha256:a64d9dbf633e2a2503afac76be521dc25d9b5765150b30d31a3914d4ae969cab

RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates sudo \
 && rm -rf /var/lib/apt/lists/*

# gopher may run anything through sudo without a password; sudo asks guest for one. Each has a
# temporary directory of its own, so that go-up's workspace is told apart from the privileged
# step's, which is in /tmp.
RUN useradd --create-home gopher \
 && useradd --create-home guest \
 && echo 'gopher ALL=(ALL) NOPASSWD: ALL' >/etc/sudoers.d/gopher \
 && echo 'guest ALL=(ALL) ALL' >/etc/sudoers.d/guest \
 && chmod 0440 /etc/sudoers.d/gopher /etc/sudoers.d/guest \
 && install -d -o gopher -g gopher -m 0700 /home/gopher/tmp \
 && install -d -o guest -g guest -m 0700 /home/guest/tmp

ENV PATH=/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
