FROM alpine:3.20.10@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc
# iproute2: Linux TUN setup; curl/socat/BusyBox: exact HTTP/UDP probes and
# dynamic services; python3: bounded half-close and zero-length UDP drivers.
RUN apk add --no-cache iproute2 curl socat busybox-extras python3
# Stay alive so the driver script can start/stop the sshvpn client with
# docker compose exec.
CMD ["tail", "-f", "/dev/null"]
