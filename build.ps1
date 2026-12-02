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
  pwsh ./build.ps1 package                # архивы, пакеты .ipk и SHA256SUMS для релиза в dist/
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

# Release archive per architecture: appquota/{appquota, install.sh, uninstall.sh, config.example.json, LICENSE}.
# Entware package architecture (opkg print-architecture) per build target.
$IpkArch = @{ mipsel = 'mipsel-3.4'; aarch64 = 'aarch64-3.10' }

# opkg version: tag v1.2.3 → 1.2.3-1; commits after it → 1.2.3+git<N>.<sha>-1; no tag → 0.0.0+git.<sha>-1.
function Get-PkgVersion {
  $v = Get-Version
  $up = switch -Regex ($v) {
    '^v(\d+(?:\.\d+)*)$' { $Matches[1]; break }
    '^v(\d+(?:\.\d+)*)-(\d+)-g([0-9a-f]+)' { "$($Matches[1])+git$($Matches[2]).$($Matches[3])"; break }
    '^v(\d+(?:\.\d+)*)-dirty$' { "$($Matches[1])+dirty"; break }
    '^([0-9a-f]+)' { "0.0.0+git.$($Matches[1])"; break }
    default { '0.0.0' }
  }
  if ($v -like '*-dirty' -and $up -notlike '*dirty') { $up += '.dirty' }
  "$up-1"
}

# New-TarGz writes a gzip'ed ustar archive. Modes and root ownership are set explicitly (Windows has no
# Unix permissions), the timestamp is fixed: the same sources give the same bytes.
# Entry: @{ Name = './opt/...'; Dir = $true }, @{ Name; Link = '../../sbin/appquota' } (symbolic link)
# or @{ Name; Mode = 0x1ED; Bytes = [byte[]] }.
function New-TarGz([string]$path, [object[]]$entries, [DateTimeOffset]$mtime) {
  $fs = [IO.File]::Create($path)
  $gz = [IO.Compression.GZipStream]::new($fs, [IO.Compression.CompressionLevel]::SmallestSize)
  $tw = [System.Formats.Tar.TarWriter]::new($gz, [System.Formats.Tar.TarEntryFormat]::Ustar, $false)
  try {
    foreach ($e in $entries) {
      $type = if ($e.Dir) { [System.Formats.Tar.TarEntryType]::Directory }
              elseif ($e.Link) { [System.Formats.Tar.TarEntryType]::SymbolicLink }
              else { [System.Formats.Tar.TarEntryType]::RegularFile }
      $te = [System.Formats.Tar.UstarTarEntry]::new($type, $e.Name)
      $te.Mode = [IO.UnixFileMode]$(if ($e.Dir) { 0x1ED } elseif ($e.Link) { 0x1FF } else { $e.Mode })
      if ($e.Link) { $te.LinkName = $e.Link }
      $te.Uid = 0; $te.Gid = 0; $te.UserName = 'root'; $te.GroupName = 'root'
      $te.ModificationTime = $mtime
      if (-not $e.Dir -and -not $e.Link) { $te.DataStream = [IO.MemoryStream]::new([byte[]]$e.Bytes) }
      $tw.WriteEntry($te)
    }
  } finally { $tw.Dispose(); $gz.Dispose(); $fs.Dispose() }
}

# Text files go into the package with LF line endings whatever the checkout did.
function Get-LfBytes([string]$path) { [Text.UTF8Encoding]::new($false).GetBytes(((Get-Content -Raw $path) -replace "`r`n", "`n")) }

# Build-Ipk makes dist/appquota-<arch>.ipk for opkg (Entware): data.tar.gz with /opt files, control.tar.gz
# with the control file and deploy/ipk/* scripts, wrapped in a tar.gz as OpenWrt's ipkg-build does.
function Build-Ipk([string]$arch) {
  $ts = git log -1 --format=%ct 2>$null
  $mtime = [DateTimeOffset]::FromUnixTimeSeconds($(if ($ts) { [long]$ts } else { 0 }))
  $stage = Join-Path 'dist' "ipk-$arch"
  Remove-Item -Recurse -Force $stage -ErrorAction SilentlyContinue
  New-Item -ItemType Directory -Force $stage | Out-Null

  $bin = [IO.File]::ReadAllBytes((Resolve-Path "dist/$arch/appquota"))
  $files = @(
    @{ Name = './opt/sbin/appquota'; Mode = 0x1ED; Bytes = $bin }
    @{ Name = './opt/share/appquota/config.example.json'; Mode = 0x1A4; Bytes = (Get-LfBytes deploy/config.example.json) }
    @{ Name = './opt/share/appquota/LICENSE'; Mode = 0x1A4; Bytes = (Get-LfBytes LICENSE) }
  )
  # the init entry is the binary itself (cmd/appquota/initd.go)
  $link = @{ Name = './opt/etc/init.d/S99appquota'; Link = '../../sbin/appquota' }
  $dirs = './', './opt/', './opt/sbin/', './opt/etc/', './opt/etc/init.d/', './opt/share/', './opt/share/appquota/' |
    ForEach-Object { @{ Name = $_; Dir = $true } }
  New-TarGz "$stage/data.tar.gz" (@($dirs) + $files + $link) $mtime

  $size = ($files | ForEach-Object { $_.Bytes.Length } | Measure-Object -Sum).Sum
  $control = @"
Package: appquota
Version: $(Get-PkgVersion)
Source: https://github.com/diaskooo/app-quota-keenetic
SourceName: appquota
License: MIT
Section: utils
URL: https://github.com/diaskooo/app-quota-keenetic
Maintainer: Evgeny Glushkov
Architecture: $($IpkArch[$arch])
Installed-Size: $size
Description: Daily per-app screen-time quotas for Keenetic / Netcraze routers.
 Counts active minutes with the router's traffic classifier (NTCE) and blocks the app
 with the built-in application filter once the daily quota is spent. Web UI on 127.0.0.1:8091.

"@ -replace "`r`n", "`n"
  $ctl = @(@{ Name = './'; Dir = $true }, @{ Name = './control'; Mode = 0x1A4; Bytes = [Text.UTF8Encoding]::new($false).GetBytes($control) })
  foreach ($s in 'preinst', 'postinst', 'prerm', 'postrm') { $ctl += @{ Name = "./$s"; Mode = 0x1ED; Bytes = (Get-LfBytes "deploy/ipk/$s") } }
  New-TarGz "$stage/control.tar.gz" $ctl $mtime

  $out = "dist/appquota-$arch.ipk"
  New-TarGz $out @(
    @{ Name = './debian-binary'; Mode = 0x1A4; Bytes = [Text.Encoding]::ASCII.GetBytes("2.0`n") }
    @{ Name = './data.tar.gz'; Mode = 0x1A4; Bytes = [IO.File]::ReadAllBytes((Resolve-Path "$stage/data.tar.gz")) }
    @{ Name = './control.tar.gz'; Mode = 0x1A4; Bytes = [IO.File]::ReadAllBytes((Resolve-Path "$stage/control.tar.gz")) }
  ) $mtime
  Remove-Item -Recurse -Force $stage
  Write-Host ("{0}: {1:N2} МБ ({2})" -f $out, ((Get-Item $out).Length / 1MB), (Get-PkgVersion))
}

function Build-Package([string]$arch) {
  Build-Router $arch
  $stage = Join-Path 'dist' "pkg-$arch"
  Remove-Item -Recurse -Force $stage -ErrorAction SilentlyContinue
  $dir = New-Item -ItemType Directory -Force (Join-Path $stage 'appquota')
  Copy-Item "dist/$arch/appquota", deploy/install.sh, deploy/uninstall.sh, deploy/config.example.json, LICENSE $dir
  $archive = "dist/appquota-$arch.tar.gz"
  Invoke-Checked "tar $arch" { tar -czf $archive -C $stage appquota }
  Remove-Item -Recurse -Force $stage
  Write-Host ("{0}: {1:N2} МБ" -f $archive, ((Get-Item $archive).Length / 1MB))
  Build-Ipk $arch
  Build-Opt $arch
}

# Build-Opt makes dist/appquota-<arch>-opt.tar.gz: a tree relative to /opt, as the Entware installer is laid out,
# for installing from the router's web panel without Entware ("opkg disk storage:/ <URL>" unpacks it into /opt
# and the router starts /opt/etc/init.d/* — here the binary itself). No config: the service creates one, so
# unpacking it again over an installation only replaces the binary.
function Build-Opt([string]$arch) {
  $ts = git log -1 --format=%ct 2>$null
  $mtime = [DateTimeOffset]::FromUnixTimeSeconds($(if ($ts) { [long]$ts } else { 0 }))
  $dirs = 'sbin/', 'etc/', 'etc/init.d/', 'share/', 'share/appquota/' | ForEach-Object { @{ Name = $_; Dir = $true } }
  $out = "dist/appquota-$arch-opt.tar.gz"
  New-TarGz $out (@($dirs) + @(
      @{ Name = 'sbin/appquota'; Mode = 0x1ED; Bytes = [IO.File]::ReadAllBytes((Resolve-Path "dist/$arch/appquota")) }
      @{ Name = 'etc/init.d/S99appquota'; Link = '../../sbin/appquota' }
      @{ Name = 'share/appquota/config.example.json'; Mode = 0x1A4; Bytes = (Get-LfBytes deploy/config.example.json) }
      @{ Name = 'share/appquota/LICENSE'; Mode = 0x1A4; Bytes = (Get-LfBytes LICENSE) }
      # a reinstallation from this archive switches a service switched off on the page back on (the service
      # deletes the file at start, see reenableAfterUnpack in cmd/appquota)
      @{ Name = 'share/appquota/reenable'; Mode = 0x1A4; Bytes = [Text.Encoding]::UTF8.GetBytes("unpacked, not started yet`n") }
    )) $mtime
  Write-Host ("{0}: {1:N2} МБ" -f $out, ((Get-Item $out).Length / 1MB))
}

# SHA256SUMS lists every release file; the update from the page checks the downloaded archive against it.
function Write-Sums {
  $lines = Get-ChildItem dist -File | Where-Object { $_.Name -like 'appquota-*.tar.gz' -or $_.Name -like 'appquota-*.ipk' } |
    Sort-Object Name | ForEach-Object { '{0}  {1}' -f (Get-FileHash -Algorithm SHA256 $_.FullName).Hash.ToLower(), $_.Name }
  [IO.File]::WriteAllText((Join-Path $PWD 'dist/SHA256SUMS'), (($lines -join "`n") + "`n"))
  Write-Host "dist/SHA256SUMS: $($lines.Count) файлов"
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
  # an init entry of 0.1.x is a shell script with MODE= in it: the mode moves into the config, the entry
  # becomes a link to the binary (as install.sh does)
  # the new binary must run before the service is stopped: "uname -m" says "mips" on little-endian KN-2310 too,
  # so a build for the wrong MIPS is caught only by running it; on failure the old binary stays in place
  $cmd = "chmod +x $RemotePath.new && { $RemotePath.new version >/dev/null || { rm -f $RemotePath.new; echo 'appquota: the new binary does not run on this router' >&2; exit 1; }; }" +
    " && ([ -e $init ] && $init stop || true) && mv $RemotePath.new $RemotePath" +
    " && if [ -f $init ] && [ ! -L $init ] && grep -q '^MODE=run' $init; then $RemotePath mode run -if-unset; fi" +
    " && ln -sf ../../sbin/appquota $init && $init start && $RemotePath version"
  Invoke-Checked 'install' { ssh -p $SshPort "root@$Router" $cmd }
}

switch ($Target) {
  'vet'     { Test-Vet }
  'test'    { Test-Unit }
  'build'   { Get-Arches $Arch | ForEach-Object { Build-Router $_ } }
  'package' { Get-Arches $Arch | ForEach-Object { Build-Package $_ }; Write-Sums }
  'deploy'  { Deploy-Router }
  'all'     { Test-Vet; Test-Unit; Get-Arches $Arch | ForEach-Object { Build-Router $_ } }
}
