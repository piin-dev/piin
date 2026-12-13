$ErrorActionPreference = 'Stop'

$Repo = if ($env:PIIN_REPO) { $env:PIIN_REPO } else { 'TNTcraftHIM/piin' }
$InstallDir = if ($env:PIIN_INSTALL_DIR) { $env:PIIN_INSTALL_DIR } else { Join-Path $HOME '.local\bin' }

New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
$Dest = Join-Path $InstallDir 'piin.exe'

Write-Host "Installing Piin (windows/amd64) from $Repo..."

$tag = $null
try {
    $release = Invoke-RestMethod -Uri "https://api.github.com/repos/$Repo/releases/latest" -Headers @{ 'User-Agent' = 'piin-installer' }
    $tag = $release.tag_name
} catch {
    $tag = $null
}

if ($tag) {
    $url = "https://github.com/$Repo/releases/download/$tag/piin_windows_amd64.exe"
    Write-Host "Downloading $url..."
    Invoke-WebRequest -UseBasicParsing -Uri $url -OutFile $Dest
    Write-Host "Installed piin $tag to $Dest"
} elseif (Get-Command go -ErrorAction SilentlyContinue) {
    Write-Host "No published GitHub Release found yet; building via 'go install'..."
    $env:CGO_ENABLED = '0'
    go install "github.com/$Repo@latest"
    Write-Host "Installed via go install (ensure $(go env GOPATH)\bin is in PATH)."
} else {
    throw "No published release found and Go is not installed. Install Go 1.24+ or visit https://github.com/$Repo/releases"
}

Write-Host ""
Write-Host "Next steps:"
Write-Host "  piin init --data .\data"
Write-Host "  piin serve --data .\data"
Write-Host "  # Optional private HTTPS with no public IP:"
Write-Host "  tailscale serve --bg 8765"
