<#
.SYNOPSIS
  Снимает фикстуры для тестов с роутера Keenetic через RCI (только чтение) и обезличивает их.
.DESCRIPTION
  Пароль берётся из $env:KEENETIC_PASSWORD или запрашивается. В репозиторий попадают только
  обезличенные файлы testdata/*.json: MAC-адреса и имена всех устройств заменяются на синтетические,
  поля с паролями/ключами удаляются. Реальные MAC в репозиторий не попадают никогда.
  Устройства, на которые ссылаются тесты, задаются в -Device как '<реальный MAC>=<MAC в фикстуре>=<имя>':
  им назначается постоянный синтетический MAC и имя (диапазоны 02:00:00:00:0a:xx — случайный MAC,
  00:00:5e:00:53:xx — заводской, RFC 7042), так что повторный снимок не ломает тесты.
  Остальные устройства получают 02:00:00:00:00:NN и имя device-00NN.
.EXAMPLE
  pwsh ./tools/capture.ps1 -Device '<MAC планшета>=02:00:00:00:0a:01=TAB-01','<MAC ПК>=00:00:5e:00:53:01=home pc' -RrdMac '<MAC планшета>' -AbsentMac '<MAC незарегистрированного устройства в сети>'
#>
param(
  [string]$Router = '192.168.1.1',
  [string]$Login = 'admin',
  [string[]]$Device = @(),
  [string]$RrdMac,
  [string[]]$RrdApps = @('28'),
  [string[]]$RrdGroups = @('2056'),
  # An online unregistered device: the per-host traffic chart has no data for it (error-shape fixture).
  [string]$AbsentMac,
  [string]$OutDir = (Join-Path $PSScriptRoot '..\testdata'),
  # Re-sanitize the existing fixtures in OutDir without contacting the router.
  [switch]$SanitizeOnly
)
$ErrorActionPreference = 'Stop'
# `pwsh -File` passes comma lists as one string: normalize all list parameters.
function Split-List([string[]]$v) { @($v | ForEach-Object { $_ -split ',' } | ForEach-Object { $_.Trim() } | Where-Object { $_ }) }
$Device = Split-List $Device
$RrdApps = @(Split-List $RrdApps | ForEach-Object { [int]$_ })
$RrdGroups = @(Split-List $RrdGroups | ForEach-Object { [int]$_ })

# --- sanitizing ------------------------------------------------------------
$macRe = '(?i)\b([0-9a-f]{2}:){5}[0-9a-f]{2}\b'
$fixed = @{}   # real MAC -> @{ Mac = fixture MAC; Name = fixture name }
foreach ($d in $Device) {
  $real, $mac, $name = $d -split '=', 3
  if ($real -notmatch '^([0-9a-fA-F]{2}:){5}[0-9a-fA-F]{2}$' -or $mac -notmatch '^(02:00:00:00:0a|00:00:5e:00:53):[0-9a-f]{2}$' -or -not $name) {
    throw "-Device '$d': нужно '<реальный MAC>=<02:00:00:00:0a:xx | 00:00:5e:00:53:xx>=<имя>'"
  }
  $fixed[$real.ToLower()] = @{ Mac = $mac; Name = $name }
}
# Already synthetic MACs stay as they are (re-sanitizing is idempotent); named test devices keep their names.
function Test-Synthetic([string]$m) { $m.StartsWith('02:00:00:00:') -or $m.StartsWith('00:00:5e:00:53:') }
function Test-NamedFixture([string]$m) { $m.StartsWith('02:00:00:00:0a:') -or $m.StartsWith('00:00:5e:00:53:') }
$macMap = @{}
function Get-FakeMac([string]$mac) {
  $m = $mac.ToLower()
  if ($fixed[$m]) { return $fixed[$m].Mac }
  if (Test-Synthetic $m) { return $m }
  if (-not $macMap[$m]) { $macMap[$m] = '02:00:00:00:{0:x2}:{1:x2}' -f [int][Math]::Floor(($macMap.Count + 1) / 256), (($macMap.Count + 1) % 256) }
  $macMap[$m]
}
# Text-level pass: secrets and every MAC address anywhere in the document.
function Protect-Text([string]$json) {
  $json = $json -replace '"(password|psk|key|secret|token|passphrase)"\s*:\s*"[^"]*"', '"$1":"<redacted>"'
  $json = $json -replace 'ns3 [A-Za-z0-9+/=]+', 'ns3 <redacted>'
  # RCI access tokens: the answer of "authentication token generate" and the token list
  $json = $json -replace '"(truncated-value|fingerprint)"\s*:\s*"[^"]*"', '"$1":"<redacted>"'
  $json = $json -replace '"value"\s*:\s*"[A-Za-z0-9._~+/=-]{16,}"', '"value":"<redacted>"'
  [regex]::Replace($json, $macRe, { param($mm) Get-FakeMac $mm.Value })
}
# Object-level pass (recursive, every fixture): any object that carries a `mac` gets the fixture name of its
# -Device entry or a generic name/hostname; Wi-Fi network names and the router hostname are replaced everywhere.
function Protect-Object($o) {
  if ($null -eq $o) { return }
  if ($o -is [System.Collections.IEnumerable] -and $o -isnot [string]) { foreach ($x in $o) { Protect-Object $x }; return }
  if ($o -isnot [System.Management.Automation.PSCustomObject]) { return }
  $props = $o.PSObject.Properties
  if ($props['mac'] -and $o.mac -is [string]) {
    $m = $o.mac.ToLower()
    $name = if ($fixed[$m]) { $fixed[$m].Name } elseif (-not (Test-NamedFixture $m)) { 'device-' + ((Get-FakeMac $m) -replace ':', '').Substring(8) }
    if ($name) { foreach ($p in 'name', 'hostname') { if ($props[$p] -and $o.$p) { $o.$p = $name } } }
  } elseif (-not $props['mac'] -and $props['hostname'] -and $o.hostname) {
    $o.hostname = 'keenetic'
  }
  foreach ($p in 'ssid', 'domainname') { if ($props[$p] -and $o.$p -is [string] -and $o.$p) { $o.$p = 'redacted' } }
  foreach ($p in @($props)) { if ($p.Value -isnot [string]) { Protect-Object $p.Value } }
}

New-Item -ItemType Directory -Force $OutDir | Out-Null
function Save-Fixture([string]$name, [string]$json) {
  $path = Join-Path $OutDir $name
  # -NoEnumerate keeps single-answer batches as arrays
  $obj = $json | ConvertFrom-Json -Depth 50 -NoEnumerate
  Protect-Object $obj
  $pretty = ConvertTo-Json -InputObject $obj -Depth 50
  [IO.File]::WriteAllText($path, (Protect-Text $pretty) + "`n", (New-Object Text.UTF8Encoding($false)))
  Write-Host "  $name ($([math]::Round((Get-Item $path).Length / 1KB, 1)) КБ)"
}

if ($SanitizeOnly) {
  Get-ChildItem $OutDir -Filter 'rci_*.json' | ForEach-Object { Save-Fixture $_.Name ([IO.File]::ReadAllText($_.FullName)) }
  Write-Host "Повторно обезличено: $OutDir"
  return
}

$password = $env:KEENETIC_PASSWORD
if (-not $password) { $password = [Net.NetworkCredential]::new('', (Read-Host "Пароль $Login@$Router" -AsSecureString)).Password }

# --- RCI session -----------------------------------------------------------
$base = "http://$Router"
$sess = New-Object Microsoft.PowerShell.Commands.WebRequestSession
function Get-HexHash([string]$algo, [string]$s) {
  -join ([System.Security.Cryptography.HashAlgorithm]::Create($algo).ComputeHash([Text.Encoding]::UTF8.GetBytes($s)) | ForEach-Object { $_.ToString('x2') })
}
$r = Invoke-WebRequest "$base/auth" -WebSession $sess -SkipHttpErrorCheck -UseBasicParsing
if ([int]$r.StatusCode -eq 401) {
  $md5 = Get-HexHash 'MD5' "${Login}:$($r.Headers['X-NDM-Realm']):${password}"
  $body = @{ login = $Login; password = (Get-HexHash 'SHA256' "$($r.Headers['X-NDM-Challenge'])$md5") } | ConvertTo-Json
  $a = Invoke-WebRequest "$base/auth" -Method Post -Body $body -ContentType 'application/json' -WebSession $sess -SkipHttpErrorCheck -UseBasicParsing
  if ([int]$a.StatusCode -ne 200) { throw "Авторизация не прошла: HTTP $($a.StatusCode)" }
}

# Raw RCI POST: returns the JSON text exactly as the router sent it.
function Invoke-Rci([object[]]$commands) {
  $req = ConvertTo-Json -InputObject $commands -Depth 10 -Compress
  (Invoke-WebRequest "$base/rci/" -Method Post -ContentType 'application/json' -Body $req -WebSession $sess -UseBasicParsing).Content
}

Write-Host "Снимаю фикстуры с $Router → $OutDir"

Save-Fixture 'rci_show_ip_hotspot.json'        (Invoke-Rci @(@{ show = @{ ip = @{ hotspot = @{} } } }))

Save-Fixture 'rci_show_ntce_hosts.json'        (Invoke-Rci @(@{ show = @{ ntce = @{ hosts = @{} } } }))
Save-Fixture 'rci_show_ntce_applications.json' (Invoke-Rci @(@{ show = @{ ntce = @{ applications = @{} } } }))
Save-Fixture 'rci_show_ntce_groups.json'       (Invoke-Rci @(@{ show = @{ ntce = @{ groups = @{} } } }))
Save-Fixture 'rci_show_ntce_status.json'       (Invoke-Rci @(@{ show = @{ ntce = @{ status = @{} } } }))
Save-Fixture 'rci_show_ntce_filter.json'       (Invoke-Rci @(@{ show = @{ ntce = @{ filter = @{} } } }))
Save-Fixture 'rci_show_clock_date.json'        (Invoke-Rci @(@{ show = @{ clock = @{ date = @{} } } }))
Save-Fixture 'rci_show_system.json'            (Invoke-Rci @(@{ show = @{ system = @{} } }))

if ($RrdMac) {
  foreach ($d in 0..3) {
    $cmds = @()
    foreach ($app in $RrdApps) { $cmds += @{ show = @{ ntce = @{ rrd = @{ mac = $RrdMac; application = $true; 'application-id' = $app; attrib = 'sumbytes'; detail = $d } } } } }
    foreach ($g in $RrdGroups) { $cmds += @{ show = @{ ntce = @{ rrd = @{ mac = $RrdMac; group = $true; 'group-id' = $g; attrib = 'sumbytes'; detail = $d } } } } }
    Save-Fixture "rci_show_ntce_rrd_detail$d.json" (Invoke-Rci $cmds)
  }
  # error shape: an application this host never used
  Save-Fixture 'rci_show_ntce_rrd_absent.json' (Invoke-Rci @(@{ show = @{ ntce = @{ rrd = @{ mac = $RrdMac; application = $true; 'application-id' = 999999; attrib = 'sumbytes'; detail = 1 } } } }))
  # all traffic of the host (router's own per-host accounting, not NTCE)
  foreach ($d in 1, 3) {
    Save-Fixture "rci_show_ip_hotspot_chart_detail$d.json" (Invoke-Rci @(@{ show = @{ ip = @{ hotspot = @{ chart = @{ items = $RrdMac; detail = $d; attributes = 'sumbytes' } } } } }))
  }
}
# error shape of the per-host chart: a host without data (an unregistered device has none)
if ($AbsentMac) {
  Save-Fixture 'rci_show_ip_hotspot_chart_absent.json' (Invoke-Rci @(@{ show = @{ ip = @{ hotspot = @{ chart = @{ items = $AbsentMac; detail = 1; attributes = 'sumbytes' } } } } }))
}

Write-Host "Обезличено MAC: $($macMap.Count), именованных устройств (-Device): $($fixed.Count)"
