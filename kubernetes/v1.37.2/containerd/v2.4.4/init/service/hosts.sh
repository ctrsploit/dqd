#!/bin/bash
HOSTNAME="kubernetes-1-37-2-containerd-2-4-4"

IP=""
for _ in $(seq 1 30); do
  IP=$(ip -4 addr show eth1 2>/dev/null | awk '/inet / {print $2}' | cut -d/ -f1 | head -n1)
  if [ -z "$IP" ]; then
    IP=$(ip -4 addr show eth0 2>/dev/null | awk '/inet / {print $2}' | cut -d/ -f1 | head -n1)
  fi
  if [ -n "$IP" ]; then
    break
  fi
  sleep 1
done
if [ -z "$IP" ]; then
  echo "Error: Failed to get IP from either eth1 or eth0" >&2
  exit 1
fi
sed -i "/[[:space:]]${HOSTNAME}$/d" /etc/hosts
echo "$IP ${HOSTNAME}" >> /etc/hosts
echo "setup-hosts.sh: Successfully mapped second IP $IP to $HOSTNAME in /etc/hosts"
