# Run this with pwsh -File scripts/integration.ps1 (Docker Linux containers).
$ErrorActionPreference = 'Stop'
$prefix = "sas-lab-" + [guid]::NewGuid().ToString("N").Substring(0, 12)
$bin = Join-Path ([IO.Path]::GetTempPath()) "$prefix.test"
$networks = @()
$fixtures = @()
$image = 'ghcr.io/mhsanaei/3x-ui:v3.12.0'
$previous = @($env:GOOS, $env:GOARCH, $env:CGO_ENABLED, $env:SAS_LAB_PASSWORD, $env:SAS_LAB_PASSWORD_A, $env:SAS_LAB_PASSWORD_B)
Push-Location -LiteralPath (Join-Path $PSScriptRoot '..')
try {
    $env:GOOS = 'linux'
    $env:GOARCH = 'amd64'
    $env:CGO_ENABLED = '0'
    $env:SAS_LAB_PASSWORD_A = [guid]::NewGuid().ToString('N')
    $env:SAS_LAB_PASSWORD_B = [guid]::NewGuid().ToString('N')
    go test -c -tags integration -o $bin .
    if ($LASTEXITCODE -ne 0) { throw 'Test build failed' }
    # Only the test process can reach both independent panels. No host ports
    # are published, and the panels have neither a shared network nor credentials.
    foreach ($key in @('a', 'b')) {
        $network = "$prefix-$key"
        docker network create --internal $network | Out-Null
        if ($LASTEXITCODE -ne 0) { throw 'Network creation failed' }
        $networks += $network
        $env:SAS_LAB_PASSWORD = if ($key -eq 'a') { $env:SAS_LAB_PASSWORD_A } else { $env:SAS_LAB_PASSWORD_B }
        $id = docker run --name "$prefix-$key" --network $network --network-alias "sas-it-$key-28939" -d `
            --security-opt no-new-privileges --env XUI_ENABLE_FAIL2BAN=false --env SAS_LAB_PASSWORD `
            --env XUI_INIT_WEB_BASE_PATH=/lab/ --env XUI_PORT=2053 --entrypoint /bin/sh `
            $image -c '/app/x-ui setting -username isolated-admin -password "$SAS_LAB_PASSWORD" -webBasePath /lab/ -port 2053 >/dev/null && exec /app/x-ui'
        if ($LASTEXITCODE -ne 0) { throw 'Could not start test panel' }
        $fixtures += $id
    }
    $runner = docker run --name "$prefix-test" --network $networks[0] -d `
        --security-opt no-new-privileges --env SAS_LAB_PASSWORD_A --env SAS_LAB_PASSWORD_B `
        --entrypoint /bin/sh $image -c 'exec sleep 300'
    if ($LASTEXITCODE -ne 0) { throw 'Could not start test runner' }
    $fixtures += $runner
    docker network connect $networks[1] $runner
    if ($LASTEXITCODE -ne 0) { throw 'Could not connect runner to second panel' }
    Start-Sleep -Seconds 4
    docker cp $bin ($runner + ':/tmp/integration')
    if ($LASTEXITCODE -ne 0) { throw 'Test copy failed' }
    docker exec -e SAS_DISPOSABLE_LAB=1 $runner /bin/sh -c 'chmod 700 /tmp/integration && /tmp/integration -test.v -test.run ^TestNativePanels$ -test.timeout 140s'
    if ($LASTEXITCODE -ne 0) { throw 'Native integration test failed' }
} finally {
    foreach ($id in $fixtures) { docker rm -fv $id | Out-Null }
    foreach ($network in $networks) { docker network rm $network | Out-Null }
    if (Test-Path -LiteralPath $bin -PathType Leaf) { Remove-Item -LiteralPath $bin }
    $env:GOOS, $env:GOARCH, $env:CGO_ENABLED, $env:SAS_LAB_PASSWORD, $env:SAS_LAB_PASSWORD_A, $env:SAS_LAB_PASSWORD_B = $previous
    Pop-Location
}
