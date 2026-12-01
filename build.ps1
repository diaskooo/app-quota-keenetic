<#
.SYNOPSIS
  Сборка и проверки appquota.
.DESCRIPTION
  Архитектуры роутеров (имена — как у установщиков Entware):
    mipsel  — mipselsf-k3.4: Keenetic Hero 4G (KN-2310) и другие модели на MT7621/MT7628;
    aarch64 — aarch64-k3.10: Netcraze Hopper (NC-3811), Keenetic Hopper (KN-3811) и другие модели на ARM64.
.EXAMPLE
  pwsh ./build.ps1 test
  pwsh ./build.ps1 vet
  pwsh ./build.ps1 build                  # dist/<arch>/appquota для всех архитектур
  pwsh ./build.ps1 build -Arch aarch64
  pwsh ./build.ps1 package                # dist/appquota-<arch>.tar.gz для релиза
  pwsh ./build.ps1 deploy -Router 192.168.1.1   # архитектура определяется по `uname -m` на роутере
#>
param(
  [Parameter(Position = 0)][ValidateSet('test', 'vet', 'build', 'package', 'deploy', 'all')][string]$Target = 'all',
  [ValidateSet('mipsel', 'aarch64', 'all')][string]$Arch = 'all',
  [string]$Router = '192.168.1.1',
  [int]$SshPort = 222,
  [string]$RemotePath = '/opt/sbin/appquota'
)
$ErrorActionPreference = 'Stop'
Set-Location $PSScriptRoot

# Go target and the expected ELF header (class: 1 = 32-bit, 2 = 64-bit; e_machine: 8 = MIPS, 183 = AArch64).
$Arches = [ordered]@{
  mipsel  = @{ Env = @{ GOARCH = 'mipsle'; GOMIPS = 'softfloat' }; Class = 1; Machine = 8; Name = 'ELF32 LSB MIPS' }
  aarch64 = @{ Env = @{ GOARCH = 'arm64' }; Class = 2; Machine = 183; Name = 'ELF64 LSB AArch64' }
}

function Invoke-Checked([string]$what, [scriptblock]$cmd) {
  Write-Host "==> $what" -ForegroundColor Cyan
  & $cmd
  if ($LASTEXITCODE -ne 0) { throw "$what завершилось с кодом $LASTEXITCODE" }
}

function Get-Version {
  $v = git describe --tags --always --dirty 2>$null
  if ($LASTEXITCODE -ne 0 -or -not $v) { $v = 'dev' }
  $v
}

function Get-Arches([string]$a) { if ($a -eq 'all') { @($Arches.Keys) } else { @($a) } }

function Test-Vet {
  $unformatted = gofmt -l .
  if ($unformatted) { throw "gofmt: не отформатированы файлы:`n$unformatted" }
  Invoke-Checked 'go vet' { go vet ./... }
}

function Test-Unit {
  # -race needs cgo and a C compiler; run it when gcc is available (CI/Linux), otherwise plain tests.
  if (Get-Command gcc -ErrorAction SilentlyContinue) {
    $env:CGO_ENABLED = '1'
    try { Invoke-Checked 'go test -race' { go test -race -count=1 ./... } } finally { Remove-Item Env:CGO_ENABLED -ErrorAction SilentlyContinue }
  } else {
    Write-Warning 'gcc не найден — тесты без -race (установите MinGW-w64 или запускайте в WSL для проверки гонок)'
    Invoke-Checked 'go test' { go test -count=1 ./... }
  }
}

function Build-Router([string]$arch) {
  $t = $Arches[$arch]
  $out = "dist/$arch/appquota"
  New-Item -ItemType Directory -Force (Split-Path $out) | Out-Null
  $vars = @{ GOOS = 'linux'; CGO_ENABLED = '0' } + $t.Env
  foreach ($k in $vars.Keys) { Set-Item "Env:$k" $vars[$k] }
  try {
    $ver = Get-Version
    Invoke-Checked "go build $arch ($ver)" { go build -trimpath -ldflags "-s -w -X main.version=$ver" -o $out ./cmd/appquota }
  } finally {
    foreach ($k in $vars.Keys) { Remove-Item "Env:$k" -ErrorAction SilentlyContinue }
  }
  $size = (Get-Item $out).Length / 1MB
  Write-Host ("{0}: {1:N2} МБ" -f $out, $size)
  if ($size -gt 10) { throw "$out больше 10 МБ — проверьте зависимости" }
  # ELF header: 0x7F 'E' 'L' 'F', class, little-endian (1), e_machine (2 bytes, little-endian) at offset 18
  $h = [IO.File]::ReadAllBytes((Resolve-Path $out))[0..19]
  $machine = $h[18] + 256 * $h[19]
  if ($h[0] -ne 0x7F -or $h[1] -ne 0x45 -or $h[4] -ne $t.Class -or $h[5] -ne 1 -or $machine -ne $t.Machine) {
    throw "${out}: не $($t.Name)"
  }
  Write-Host "$($t.Name) — OK"
}

# Release archive per architecture: appquota/{appquota, S99appquota, install.sh, uninstall.sh, config.example.json, LICENSE}.
function Build-Package([string]$arch) {
  Build-Router $arch
  $stage = Join-Path 'dist' "pkg-$arch"
  Remove-Item -Recurse -Force $stage -ErrorAction SilentlyContinue
  $dir = New-Item -ItemType Directory -Force (Join-Path $stage 'appquota')
  Copy-Item "dist/$arch/appquota", deploy/S99appquota, deploy/install.sh, deploy/uninstall.sh, deploy/config.example.json, LICENSE $dir
  $archive = "dist/appquota-$arch.tar.gz"
  Invoke-Checked "tar $arch" { tar -czf $archive -C $stage appquota }
  Remove-Item -Recurse -Force $stage
  Write-Host ("{0}: {1:N2} МБ" -f $archive, ((Get-Item $archive).Length / 1MB))
}

function Deploy-Router {
  $arch = $Arch
  if ($arch -eq 'all') {
    $m = ssh -p $SshPort "root@$Router" 'uname -m'
    if ($LASTEXITCODE -ne 0 -or -not $m) { throw "ssh: не удалось определить архитектуру роутера" }
    $m = "$m".Trim()
    $arch = switch -Regex ($m) { '^aarch64$' { 'aarch64' } '^mips' { 'mipsel' } default { throw "неизвестная архитектура роутера: $m" } }
    Write-Host "Роутер: $m → $arch"
  }
  Build-Router $arch
  # -O: legacy scp protocol (Entware dropbear has no sftp-server). Copy to a temp name first:
  # overwriting a running binary fails with "Text file busy".
  Invoke-Checked 'scp' { scp -O -P $SshPort "dist/$arch/appquota" "root@${Router}:$RemotePath.new" }
  $init = '/opt/etc/init.d/S99appquota'
  Invoke-Checked 'install' { ssh -p $SshPort "root@$Router" "chmod +x $RemotePath.new && ([ -x $init ] && $init stop || true) && mv $RemotePath.new $RemotePath && ([ -x $init ] && $init start || true) && $RemotePath version" }
}

switch ($Target) {
  'vet'     { Test-Vet }
  'test'    { Test-Unit }
  'build'   { Get-Arches $Arch | ForEach-Object { Build-Router $_ } }
  'package' { Get-Arches $Arch | ForEach-Object { Build-Package $_ } }
  'deploy'  { Deploy-Router }
  'all'     { Test-Vet; Test-Unit; Get-Arches $Arch | ForEach-Object { Build-Router $_ } }
}
