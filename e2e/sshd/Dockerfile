FROM alpine:3.20.10@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc
RUN apk add --no-cache openssh socat curl unzip iproute2
RUN echo 'root:testpassword' | chpasswd
RUN printf 'PermitRootLogin yes\nPasswordAuthentication yes\nAllowTcpForwarding yes\n' > /etc/ssh/sshd_config.d/sshvpn.conf
# generate host keys at build time so container startup is instant
RUN ssh-keygen -A
EXPOSE 22
