$ErrorActionPreference = 'Stop'
function Invoke-LabDocker {
    & docker @args
    if ($LASTEXITCODE) { throw "docker $args" }
}
$lab = $PSScriptRoot
$tools = (Resolve-Path "$lab/../../.tools").Path
foreach ($n in 1..3) {
    Invoke-LabDocker network create --subnet "10.211.$n.0/24" "nm-test-$n"
}
Invoke-LabDocker run -d --network nm-test-1 --ip 10.211.1.2 --name nm-router --cap-add NET_ADMIN --sysctl net.ipv4.ip_forward=1 -v "${lab}:/lab:ro" -v "${tools}:/tools:ro" nm-lab-peer
foreach ($n in 2..3) {
    Invoke-LabDocker network connect --ip "10.211.$n.2" "nm-test-$n" nm-router
    Invoke-LabDocker run -d --network "nm-test-$n" --ip "10.211.$n.3" --name "nm-wan$n" --cap-add NET_ADMIN -v "${lab}:/lab:ro" nm-lab-peer
    Invoke-LabDocker exec "nm-wan$n" ip route del default
    Invoke-LabDocker exec "nm-wan$n" ip addr add 198.18.0.1/32 dev lo
    Invoke-LabDocker exec "nm-wan$n" ip addr add 198.19.250.1/32 dev lo
    Invoke-LabDocker exec "nm-wan$n" ip addr add 1.1.1.1/32 dev lo
    Invoke-LabDocker exec -d "nm-wan$n" python3 /lab/reference.py "$n" 198.19.250.1
    Invoke-LabDocker exec -d "nm-wan$n" python3 /lab/reference.py "$n" 1.1.1.1 443
    Invoke-LabDocker exec -d "nm-wan$n" python3 /lab/reference.py "$n"
    Invoke-LabDocker exec -d "nm-wan$n" iperf3 -s
}
Invoke-LabDocker run -d --network nm-test-1 --ip 10.211.1.3 --name nm-lan --cap-add NET_ADMIN -v "${lab}:/lab:ro" nm-lab-peer
Invoke-LabDocker exec nm-lan ip route replace default via 10.211.1.2
Invoke-LabDocker exec nm-router sh /lab/init.sh
