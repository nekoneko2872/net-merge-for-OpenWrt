#!/bin/sh
set -eu
cp /lab/ubus /usr/local/bin/ubus
chmod +x /usr/local/bin/ubus
mkdir -p /etc/net-merge
dev() { ip -o addr show | awk -v ip="10.211.$1.2/24" '$4 == ip { sub(/@.*/, "", $2);print $2 }'; }
lan=$(dev 1)
a=$(dev 2)
b=$(dev 3)
ip route replace default via 10.211.2.3 dev "$a"
ip route add default via 10.211.3.3 dev "$b" metric 100
nft -f - <<EOF
table inet fw4 {
 chain forward { type filter hook forward priority filter; policy drop;
  ct state established,related accept
  iifname "$lan" accept
 }
 chain srcnat { type nat hook postrouting priority srcnat; policy accept;
  oifname { "$a", "$b" } masquerade
 }
}
EOF
cat >/tmp/interfaces.json <<EOF
{"interface":[
 {"interface":"lan","up":true,"l3_device":"$lan"},
 {"interface":"wan","up":true,"l3_device":"$a","ipv4-address":[{"address":"10.211.2.2","mask":24}],"route":[{"target":"0.0.0.0","mask":0,"nexthop":"10.211.2.3"}]},
 {"interface":"wwan","up":true,"l3_device":"$b","ipv4-address":[{"address":"10.211.3.2","mask":24}],"route":[{"target":"0.0.0.0","mask":0,"nexthop":"10.211.3.3"}]}
]}
EOF
cat >/tmp/config.json <<EOF
{"values":{"main":{".type":"global","enabled":"1","mode":"manual","probe":"198.18.0.1:8080","alternate":"198.18.0.1:8080","server":"198.18.0.1:8080","interval":"2","misses":"2","mtu":"1450"},
"a":{".type":"uplink","slot":"1","network":"wan","down":"10000","up":"10000"},
"b":{".type":"uplink","slot":"2","network":"wwan"}}}
EOF
