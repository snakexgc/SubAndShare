# Disposable end-to-end data path. Requires the 3x-ui image to be present
# locally. All networks are internal, and no container publishes host ports.
$ErrorActionPreference = 'Stop'
$name = 'sas-relay-' + [guid]::NewGuid().ToString('N').Substring(0,12)
$image = 'ghcr.io/mhsanaei/3x-ui:v3.12.0'
$bin = Join-Path ([IO.Path]::GetTempPath()) "$name.test"
$networks = @()
$containers = @()
$previous = @($env:GOOS, $env:GOARCH, $env:CGO_ENABLED, $env:SAS_FORWARD_A, $env:SAS_FORWARD_B, $env:SAS_FORWARD_PASSWORD)
Push-Location -LiteralPath (Join-Path $PSScriptRoot '..')
try {
    $env:GOOS = 'linux'
    $env:GOARCH = 'amd64'
    $env:CGO_ENABLED = '0'
    $env:SAS_FORWARD_A = [guid]::NewGuid().ToString('N')
    $env:SAS_FORWARD_B = [guid]::NewGuid().ToString('N')
    go test -c -tags integration -o $bin .
    if ($LASTEXITCODE) { throw 'Test build failed' }

    # A connects to B over the transit network only. The test container has
    # the source and destination interfaces but no transit interface.
    foreach ($side in @('a','transit','b')) {
        $network = "$name-$side"
        docker network create --internal $network | Out-Null
        if ($LASTEXITCODE) { throw 'Cannot create internal test network' }
        $networks += $network
    }
    foreach ($side in @('a','b')) {
        $env:SAS_FORWARD_PASSWORD = if ($side -eq 'a') { $env:SAS_FORWARD_A } else { $env:SAS_FORWARD_B }
        $id = docker run --pull never -d --name "$name-$side" --network "$name-$side" --network-alias "forward-$side.test" `
            --security-opt no-new-privileges --env XUI_ENABLE_FAIL2BAN=false --env SAS_FORWARD_PASSWORD `
            --env XUI_INIT_WEB_BASE_PATH=/lab/ --env XUI_PORT=2053 --entrypoint /bin/sh $image `
            -c '/app/x-ui setting -username isolated-admin -password "$SAS_FORWARD_PASSWORD" -webBasePath /lab/ -port 2053 >/dev/null && exec /app/x-ui'
        if ($LASTEXITCODE) { throw 'Cannot start disposable panel' }
        $containers += $id
        docker network connect --alias "transit-$side.test" "$name-transit" $id
        if ($LASTEXITCODE) { throw 'Cannot connect transit network' }
    }
    $runner = docker run --pull never -d --name "$name-test" --network "$name-a" --security-opt no-new-privileges `
        --env SAS_FORWARD_A --env SAS_FORWARD_B --entrypoint /bin/sh $image -c 'exec sleep 180'
    if ($LASTEXITCODE) { throw 'Cannot start test runner' }
    $containers += $runner
    docker network connect "$name-b" $runner
    if ($LASTEXITCODE) { throw 'Cannot connect destination network' }
    docker cp $bin ($runner + ':/tmp/forward.test')
    if ($LASTEXITCODE) { throw 'Cannot copy test harness' }
    Start-Sleep -Seconds 4
    docker exec --env SAS_FORWARD_LAB=1 $runner /bin/sh -c 'chmod 700 /tmp/forward.test && exec /tmp/forward.test -test.v -test.run ^TestRelayForward$ -test.timeout 120s'
    if ($LASTEXITCODE) { throw 'Relay forwarding test failed' }
} finally {
    foreach ($id in $containers) { docker rm -fv $id | Out-Null }
    foreach ($network in $networks) { docker network rm $network | Out-Null }
    if (Test-Path -LiteralPath $bin -PathType Leaf) { Remove-Item -LiteralPath $bin }
    $env:GOOS, $env:GOARCH, $env:CGO_ENABLED, $env:SAS_FORWARD_A, $env:SAS_FORWARD_B, $env:SAS_FORWARD_PASSWORD = $previous
    Pop-Location
}
