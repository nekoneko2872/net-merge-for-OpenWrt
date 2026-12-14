FROM debian:bookworm-slim
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends nftables iproute2 iperf3 iputils-ping python3 conntrack curl time procps
CMD ["sleep", "infinity"]
