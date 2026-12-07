param(
  [Parameter(Mandatory)]
  [ValidateSet('host', 'guest')]
  [string] $Role,
  [Parameter(Mandatory)]
  [string] $OwnerFile,
  [Parameter(Mandatory)]
  [string] $MetricStateFile,
  [ValidateSet('VelumLAN', 'VelumLAN-DEV')]
  [string] $AdapterName = 'VelumLAN',
  [string] $Subnet,
  [int] $GuestOffset = 0,
  [switch] $Inspect,
  [switch] $InstallDriver,
  [switch] $RestoreMetric,
  [switch] $RepairAdapter,
  [switch] $AdapterStatus,
  [switch] $AdapterOnly
)

$ErrorActionPreference = 'Stop'
$name = $AdapterName

function Get-IPv4Number([string] $address) {
  $octets = ([ipaddress]::Parse($address)).GetAddressBytes()
  return ([long]$octets[0] * 16777216 + [long]$octets[1] * 65536 + [long]$octets[2] * 256 + $octets[3])
}

function Get-LanAdapter {
  Get-NetAdapter -IncludeHidden | Where-Object Name -eq $name
}

function Test-TapDriver {
  $repository = Join-Path $env:SystemRoot 'System32\DriverStore\FileRepository'
  foreach ($directory in Get-ChildItem -LiteralPath $repository -Directory -ErrorAction Stop) {
    if ($directory.Name -match '^(oemvista|tap0901)\.inf_' -and
        (Test-Path -LiteralPath (Join-Path $directory.FullName 'tap0901.cat'))) {
      return $true
    }
  }
  return $false
}

$adapter = Get-LanAdapter
if ($adapter) {
  $owner = if (Test-Path -LiteralPath $OwnerFile) { (Get-Content -LiteralPath $OwnerFile -Raw).Trim() }
  if (!$owner -or ([guid]$adapter.InterfaceGuid) -ne ([guid]$owner)) {
    if ($AdapterStatus) { 'other-profile'; return }
    throw 'An existing adapter named VelumLAN is not owned by this app profile.'
  }
}

if ($AdapterStatus) {
  if (!$adapter) { 'missing'; return }
  $ipv4 = Get-NetIPInterface -InterfaceIndex $adapter.InterfaceIndex -AddressFamily IPv4 -ErrorAction SilentlyContinue
  if ($adapter.Status -eq 'Disabled' -or !$ipv4) { 'needs-repair' } else { 'ready' }
  return
}

if ($Inspect) {
  if ($adapter -or (Test-TapDriver)) { 'ready' } else { 'driver-required' }
  return
}

$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = [Security.Principal.WindowsPrincipal]::new($identity)
if (!$principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
  throw 'Run VelumVPN as administrator to configure the LAN adapter.'
}

function Restore-LanMetric {
  if (!(Test-Path -LiteralPath $MetricStateFile)) { return }
  $saved = Get-Content -LiteralPath $MetricStateFile -Raw | ConvertFrom-Json
  if ($adapter -and ([guid]$adapter.InterfaceGuid) -eq ([guid]$saved.InterfaceGuid)) {
    $ipv4 = Get-NetIPInterface -InterfaceIndex $adapter.InterfaceIndex -AddressFamily IPv4 -ErrorAction SilentlyContinue
    if (!$ipv4) {
      # Keep the lease so it can be restored when IPv4 becomes available.
      return
    }
    foreach ($prefix in @($saved.AddedRoutes)) {
      if (!$prefix) { continue }
      Get-NetRoute -DestinationPrefix $prefix -InterfaceIndex $adapter.InterfaceIndex `
        -PolicyStore ActiveStore -ErrorAction SilentlyContinue |
        Where-Object { $_.NextHop -eq '0.0.0.0' -and $_.RouteMetric -eq 1 } |
        Remove-NetRoute -Confirm:$false -ErrorAction SilentlyContinue
    }
    foreach ($savedRoute in @($saved.UpdatedRoutes)) {
      if (!$savedRoute) { continue }
      Get-NetRoute -DestinationPrefix $savedRoute.DestinationPrefix -InterfaceIndex $adapter.InterfaceIndex `
        -PolicyStore ActiveStore -ErrorAction SilentlyContinue |
        Where-Object {
          $_.NextHop -eq $savedRoute.NextHop -and $_.RouteMetric -eq 1 -and
          [string]$_.Protocol -eq $savedRoute.Protocol
        } |
        Select-Object -First 1 |
        Set-NetRoute -RouteMetric ([int]$savedRoute.RouteMetric) -ErrorAction SilentlyContinue
    }
  }
  if ($adapter -and ([guid]$adapter.InterfaceGuid) -eq ([guid]$saved.InterfaceGuid)) {
    if ($saved.AutomaticMetric -eq 'Enabled') {
      Set-NetIPInterface -InterfaceIndex $adapter.InterfaceIndex -AddressFamily IPv4 -AutomaticMetric Enabled
    } else {
      Set-NetIPInterface -InterfaceIndex $adapter.InterfaceIndex -AddressFamily IPv4 `
        -InterfaceMetric ([int]$saved.InterfaceMetric)
    }
    if ($saved.AssignedAddress) {
      $prefixLength = if ($saved.AssignedPrefixLength) { [int]$saved.AssignedPrefixLength } else { 30 }
      Get-NetIPAddress -InterfaceIndex $adapter.InterfaceIndex -AddressFamily IPv4 -ErrorAction SilentlyContinue |
        Where-Object { $_.IPAddress -eq $saved.AssignedAddress -and $_.PrefixLength -eq $prefixLength } |
        Remove-NetIPAddress -Confirm:$false
    }
  }
  Remove-Item -LiteralPath $MetricStateFile -Force
}

if ($RestoreMetric) {
  Restore-LanMetric
  return
}

if ($RepairAdapter -and $adapter) {
  $ownedGuid = [guid]$adapter.InterfaceGuid
  $device = @(Get-CimInstance Win32_NetworkAdapter -Filter "NetConnectionID = '$name'" |
    Where-Object { $_.GUID -and ([guid]$_.GUID) -eq $ownedGuid -and $_.PNPDeviceID })
  if ($device.Count -ne 1) { throw 'Could not identify the owned VelumLAN device for repair.' }
  $output = & "$env:SystemRoot\System32\pnputil.exe" /remove-device $device[0].PNPDeviceID 2>&1
  if ($LASTEXITCODE -eq 3010) { throw 'Restart Windows to finish repairing VelumLAN.' }
  if ($LASTEXITCODE -ne 0) { throw "Could not remove the owned VelumLAN device: $output" }
  for ($attempt = 0; $adapter -and $attempt -lt 25; $attempt++) {
    Start-Sleep -Milliseconds 200
    $adapter = Get-LanAdapter
  }
  if ($adapter) { throw 'Windows did not finish removing VelumLAN.' }
}

if (!$adapter) {
  if (!(Test-TapDriver)) {
    if (!$InstallDriver) { throw 'TAP installation was not approved.' }
    $catalog = Join-Path $PSScriptRoot 'tap0901.cat'
    $inf = Join-Path $PSScriptRoot 'OemVista.inf'
    $signature = Get-AuthenticodeSignature -LiteralPath $catalog
    if ($signature.Status -ne 'Valid' -or
        $signature.SignerCertificate.Subject -notmatch 'Microsoft Windows Hardware Compatibility Publisher') {
      throw 'Bundled TAP driver catalog signature is invalid.'
    }
    $output = & "$env:SystemRoot\System32\pnputil.exe" /add-driver $inf 2>&1
    if ($LASTEXITCODE -eq 3010) { throw 'Restart Windows to finish installing the TAP driver.' }
    if ($LASTEXITCODE -ne 0) { throw "TAP driver installation failed: $output" }
  }

  $tapctl = Join-Path $PSScriptRoot 'tapctl.exe'
  $signature = Get-AuthenticodeSignature -LiteralPath $tapctl
  if ($signature.Status -ne 'Valid' -or $signature.SignerCertificate.Subject -notmatch 'CN=OpenVPN Inc\.') {
    throw 'Bundled TAP management tool signature is invalid.'
  }
  $out = & $tapctl create --hwid 'root\tap0901' --name $name 2>&1
  if ($LASTEXITCODE -ne 0) { throw "Could not create the VelumLAN TAP adapter: $out" }
  $id = [regex]::Match(($out -join ' '), '\{[a-fA-F0-9-]{36}\}')
  if (!$id.Success) { throw 'TAP management tool returned no adapter identifier.' }
  [IO.File]::WriteAllText($OwnerFile, $id.Value)
  for ($attempt = 0; !$adapter -and $attempt -lt 15; $attempt++) {
    Start-Sleep -Milliseconds 200
    $adapter = Get-LanAdapter
  }
  if (!$adapter -or ([guid]$adapter.InterfaceGuid) -ne ([guid]$id.Value)) {
    throw 'Windows did not expose the newly created VelumLAN adapter.'
  }
}

$adapterGuid = [guid]$adapter.InterfaceGuid
if ($adapter.Status -eq 'Disabled') {
  $adapter | Enable-NetAdapter -Confirm:$false
}
$ipv4Binding = Get-NetAdapterBinding -Name $name -ComponentID 'ms_tcpip' -IncludeHidden
if (!$ipv4Binding) {
  throw 'VelumLAN has no TCP/IPv4 binding. Check the TAP driver installation.'
}
if (!$ipv4Binding.Enabled) {
  $ipv4Binding | Enable-NetAdapterBinding -Confirm:$false
}

$ipInterface = $null
for ($attempt = 0; !$ipInterface -and $attempt -lt 40; $attempt++) {
  $adapter = Get-LanAdapter
  if ($adapter -and ([guid]$adapter.InterfaceGuid) -eq $adapterGuid) {
    $ipInterface = Get-NetIPInterface -InterfaceIndex $adapter.InterfaceIndex -AddressFamily IPv4 -ErrorAction SilentlyContinue
  }
  if (!$ipInterface) { Start-Sleep -Milliseconds 200 }
}
if (!$ipInterface) { throw "VelumLAN IPv4 is bound, but Windows did not expose its IP interface (adapter status: $($adapter.Status))." }
$index = $adapter.InterfaceIndex

# The adapter can exist before Windows exposes IPv4. Recover the old lease
# only after the interface is ready, before capturing the new baseline.
Restore-LanMetric
if ($AdapterOnly) { return }

$routes = @(Get-NetRoute -AddressFamily IPv4 -PolicyStore ActiveStore | Where-Object {
  $_.InterfaceIndex -ne $index -and [int]($_.DestinationPrefix.Split('/')[1]) -ge 8
} | ForEach-Object {
  $network, $length = $_.DestinationPrefix.Split('/')
  $first = Get-IPv4Number $network
  @{ First = $first; Last = $first + [long][math]::Pow(2, 32 - [int]$length) - 1 }
})

function Test-SubnetFree([string] $candidate) {
  $first = Get-IPv4Number ($candidate.Split('/')[0])
  foreach ($route in $routes) {
    if ($first -le $route.Last -and ($first + 15) -ge $route.First) { return $false }
  }
  return $true
}

if (!$Subnet) {
  if ($Role -ne 'host') { throw 'LAN invitation has no subnet.' }
  # Try several private /16 ranges so a corporate route covering 10/8 does not block automatic selection.
  $privatePools = @('10.77', '10.121', '172.26', '172.28', '192.168')
  for ($attempt = 0; !$Subnet -and $attempt -lt 64; $attempt++) {
    $pool = $privatePools[$attempt % $privatePools.Count]
    $third = Get-Random -Minimum 1 -Maximum 255
    $fourth = 16 * (Get-Random -Minimum 0 -Maximum 16)
    $candidate = "$pool.$third.$fourth/28"
    if (Test-SubnetFree $candidate) { $Subnet = $candidate }
  }
  if (!$Subnet) { throw 'Could not find a free private LAN subnet.' }
}
if ($Subnet -notmatch '^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})/28$') {
  throw 'Enter a private IPv4 subnet in /28 format.'
}
$a = [int]$Matches[1]; $b = [int]$Matches[2]; $c = [int]$Matches[3]; $d = [int]$Matches[4]
if ($b -gt 255 -or $c -gt 255 -or $d -gt 240 -or ($d % 16) -ne 0 -or
    !($a -eq 10 -or ($a -eq 172 -and $b -ge 16 -and $b -le 31) -or ($a -eq 192 -and $b -eq 168))) {
  throw 'Enter a private IPv4 network address aligned to a /28.'
}
if (!(Test-SubnetFree $Subnet)) { throw "LAN subnet $Subnet conflicts with a route on another adapter." }
if ($Role -eq 'guest' -and ($GuestOffset -lt 2 -or $GuestOffset -gt 14)) {
  throw 'The host must assign a valid guest address.'
}
$desired = if ($Role -eq 'host') { "$a.$b.$c.$($d + 1)" } else { "$a.$b.$c.$($d + $GuestOffset)" }
$legacyAddresses = @('10.77.52.1', '10.77.52.2', '10.77.53.1', '10.77.53.2')

$current = @(Get-NetIPAddress -InterfaceIndex $index -AddressFamily IPv4 -ErrorAction SilentlyContinue)
if ($current | Where-Object { $_.PrefixOrigin -eq 'Manual' -and $_.IPAddress -ne $desired -and $_.IPAddress -notin $legacyAddresses }) {
  throw 'The VelumLAN adapter has an unexpected manual IPv4 address.'
}
if ($current | Where-Object { $_.IPAddress -eq $desired -and $_.PrefixLength -ne 28 -and $_.IPAddress -notin $legacyAddresses }) {
  throw 'The VelumLAN adapter has an unexpected IPv4 prefix length.'
}
foreach ($ip in $current | Where-Object { $_.IPAddress -in $legacyAddresses -and $_.PrefixLength -eq 30 }) {
  $ip | Remove-NetIPAddress -Confirm:$false
}

# Prefer this room's virtual LAN interface for game broadcast and multicast.
# No default gateway is installed, so ordinary internet routing is unaffected.
$ipInterface = Get-NetIPInterface -InterfaceIndex $index -AddressFamily IPv4
$savedMetric = [ordered]@{
  InterfaceGuid = [string]$adapter.InterfaceGuid
  AutomaticMetric = [string]$ipInterface.AutomaticMetric
  InterfaceMetric = [int]$ipInterface.InterfaceMetric
  AddedRoutes = @()
  UpdatedRoutes = @()
  AssignedAddress = $desired
  AssignedPrefixLength = 28
}
$routePrefixes = @('255.255.255.255/32', '224.0.0.0/4')
$routesToAdd = @()
$routesToUpdate = @()
# Record the address before applying it, then discover Windows-created routes.
[IO.File]::WriteAllText($MetricStateFile, ($savedMetric | ConvertTo-Json -Compress))
try {
  if (!($current | Where-Object { $_.IPAddress -eq $desired -and $_.PrefixLength -eq 28 })) {
    New-NetIPAddress -InterfaceIndex $index -IPAddress $desired -PrefixLength 28 -PolicyStore ActiveStore | Out-Null
  }
foreach ($prefix in $routePrefixes) {
  $existing = @(Get-NetRoute -DestinationPrefix $prefix -InterfaceIndex $index `
    -PolicyStore ActiveStore -ErrorAction SilentlyContinue |
    Where-Object { $_.NextHop -eq '0.0.0.0' })
  if ($existing.Count -eq 0) {
    $routesToAdd += $prefix
    continue
  }
  $bestRoute = $existing | Sort-Object RouteMetric | Select-Object -First 1
  if ([int]$bestRoute.RouteMetric -ne 1) {
    $routesToUpdate += [ordered]@{
      DestinationPrefix = $prefix
      NextHop = [string]$bestRoute.NextHop
      Protocol = [string]$bestRoute.Protocol
      RouteMetric = [int]$bestRoute.RouteMetric
    }
  }
}
# Persist the previous metric and intended routes before changing Windows state.
# Startup recovery can then handle a crash at any point in setup.
$savedMetric.AddedRoutes = $routesToAdd
$savedMetric.UpdatedRoutes = $routesToUpdate
[IO.File]::WriteAllText($MetricStateFile, ($savedMetric | ConvertTo-Json -Compress))
  Set-NetIPInterface -InterfaceIndex $index -AddressFamily IPv4 -InterfaceMetric 1
  foreach ($savedRoute in $routesToUpdate) {
    Get-NetRoute -DestinationPrefix $savedRoute.DestinationPrefix -InterfaceIndex $index `
      -PolicyStore ActiveStore -ErrorAction Stop |
      Where-Object {
        $_.NextHop -eq $savedRoute.NextHop -and $_.RouteMetric -eq [int]$savedRoute.RouteMetric -and
        [string]$_.Protocol -eq $savedRoute.Protocol
      } |
      Select-Object -First 1 |
      Set-NetRoute -RouteMetric 1 -ErrorAction Stop
  }
  foreach ($prefix in $routesToAdd) {
    New-NetRoute -DestinationPrefix $prefix -InterfaceIndex $index -NextHop '0.0.0.0' `
      -RouteMetric 1 -PolicyStore ActiveStore | Out-Null
  }
} catch {
  Restore-LanMetric
  throw
}
Write-Output "LAN-SUBNET:$Subnet"
