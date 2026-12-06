FROM alpine:3.20
# iproute2: the linux client shells out to `ip` for TUN setup (pkg/tun
# tun_linux.go); curl: the driver script's tunnel assertions; socat and
# busybox-extras (httpd): TCP/UDP services for the two-client peer smoke.
RUN apk add --no-cache iproute2 curl socat busybox-extras
# Stay alive so the driver script can start/stop the sshvpn client with
# docker compose exec.
CMD ["tail", "-f", "/dev/null"]
