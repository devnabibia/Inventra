param(
    [ValidateSet(100, 250, 500, 1000)]
    [int]$TargetVUs = 100
)

$ErrorActionPreference = "Stop"
$repoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
$workDir = Join-Path $repoRoot ".local-staging"
New-Item -ItemType Directory -Force -Path $workDir | Out-Null

$previous = @{
    APP_ENV = $env:APP_ENV
    API_KEY = $env:API_KEY
    DATABASE_URL = $env:DATABASE_URL
    DB_PATH = $env:DB_PATH
    ADDR = $env:ADDR
    INVENTRA_BASE_URL = $env:INVENTRA_BASE_URL
    INVENTRA_TOKEN = $env:INVENTRA_TOKEN
    TARGET_VUS = $env:TARGET_VUS
}
$apiProcess = $null
$stdout = Join-Path $workDir "api.stdout.log"
$stderr = Join-Path $workDir "api.stderr.log"

try {
    if (-not (Get-Command go -ErrorAction SilentlyContinue)) { throw "Go is not installed or not on PATH." }
    if (-not (Get-Command k6 -ErrorAction SilentlyContinue)) { throw "k6 is not installed or not on PATH." }

    # This harness is deliberately local-only and uses its own isolated test database.
    $env:APP_ENV = "development"
    $env:API_KEY = ""
    $env:DATABASE_URL = ""
    $env:DB_PATH = (Join-Path $workDir "inventra-staging.db")
    $env:ADDR = "127.0.0.1:18081"

    Push-Location $repoRoot
    try {
        Write-Host "Building Inventra API..."
        & go build -o (Join-Path $workDir "inventra.exe") .
        if ($LASTEXITCODE -ne 0) { throw "Go build failed." }
    }
    finally {
        Pop-Location
    }

    Write-Host "Starting isolated API at http://127.0.0.1:18081 ..."
    $apiProcess = Start-Process -FilePath (Join-Path $workDir "inventra.exe") -WorkingDirectory $repoRoot -PassThru -RedirectStandardOutput $stdout -RedirectStandardError $stderr

    $ready = $false
    for ($i = 0; $i -lt 40; $i++) {
        if ($apiProcess.HasExited) {
            throw "Local API exited early. Inspect $stderr"
        }
        try {
            $health = Invoke-RestMethod -Uri "http://127.0.0.1:18081/health" -TimeoutSec 2
            if ($health.status -eq "ok") { $ready = $true; break }
        }
        catch { Start-Sleep -Milliseconds 750 }
    }
    if (-not $ready) { throw "Local API did not become healthy. Inspect $stdout and $stderr" }

    $base = "http://127.0.0.1:18081"
    $suffix = [Guid]::NewGuid().ToString("N").Substring(0, 12)
    $account = @{
        business_name = "Inventra Load Test $suffix"
        full_name = "Load Test Owner"
        email = "load-$suffix@example.test"
        password = "LoadTest-$([Guid]::NewGuid().ToString('N'))-Aa9!"
    }
    $registered = Invoke-RestMethod -Method Post -Uri "$base/auth/register" -ContentType "application/json" -Body ($account | ConvertTo-Json)
    $token = $registered.token
    if ([string]::IsNullOrWhiteSpace($token)) { throw "Registration did not return a bearer token." }

    $headers = @{ Authorization = "Bearer $token" }
    $branches = @()
    foreach ($branchCode in @("LOAD-A-$suffix", "LOAD-B-$suffix")) {
        $branch = Invoke-RestMethod -Method Post -Uri "$base/branches" -Headers $headers -ContentType "application/json" -Body (@{ code = $branchCode; name = "Synthetic $branchCode" } | ConvertTo-Json)
        $branches += $branch
    }

    for ($i = 1; $i -le 20; $i++) {
        $product = Invoke-RestMethod -Method Post -Uri "$base/products" -Headers $headers -ContentType "application/json" -Body (@{
            sku = "LOAD-$suffix-$i"
            name = "Synthetic product $i"
            category = "Load-test"
            unit_price = 125.50
            cost_price = 80.00
            reorder_level = 10
        } | ConvertTo-Json)
        foreach ($branch in $branches) {
            $null = Invoke-RestMethod -Method Post -Uri "$base/stock/receive" -Headers $headers -ContentType "application/json" -Body (@{
                branch_id = $branch.id
                product_id = $product.id
                quantity = 1000
            } | ConvertTo-Json)
        }
    }

    # Verify all read endpoints used by k6 respond before applying load.
    foreach ($path in @("/products?limit=50", "/stock?limit=50", "/sales?limit=20", "/reports/low-stock")) {
        $null = Invoke-RestMethod -Uri "$base$path" -Headers $headers
    }

    $env:INVENTRA_BASE_URL = $base
    $env:INVENTRA_TOKEN = $token
    $env:TARGET_VUS = "$TargetVUs"

    Write-Host "Synthetic tenant seeded: 2 branches, 20 products, 40 stock records."
    Write-Host "Running read-only k6 test at $TargetVUs virtual users."
    Push-Location $repoRoot
    try {
        & k6 run "loadtest/inventra-read.js"
        if ($LASTEXITCODE -ne 0) { throw "k6 returned exit code $LASTEXITCODE." }
    }
    finally {
        Pop-Location
    }
}
finally {
    if ($apiProcess -and -not $apiProcess.HasExited) {
        Stop-Process -Id $apiProcess.Id -Force
        Wait-Process -Id $apiProcess.Id -ErrorAction SilentlyContinue
    }
    foreach ($key in $previous.Keys) {
        if ($null -eq $previous[$key]) {
            Remove-Item -Path "Env:$key" -ErrorAction SilentlyContinue
        }
        else {
            Set-Item -Path "Env:$key" -Value $previous[$key]
        }
    }
}

Write-Host "Local staging run completed. Database and API logs remain in .local-staging for inspection."
