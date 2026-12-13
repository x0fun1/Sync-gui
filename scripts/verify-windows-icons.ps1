param(
    [Parameter(Mandatory = $true)][string[]]$Executables,
    [string]$Icon = 'build/windows/icon.ico'
)

$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Drawing
function Get-SyncIconDigest([string]$Path, [int]$Size) {
    $resolved = (Resolve-Path -LiteralPath $Path).Path
    $image = [System.Drawing.Icon]::ExtractIcon($resolved, 0, $Size)
    if (-not $image) { throw "Missing icon in $Path" }
    try {
        if ($image.Width -ne $Size -or $image.Height -ne $Size) {
            throw "Unexpected icon dimensions in $Path at $Size px"
        }
        $bitmap = $image.ToBitmap()
        $output = [IO.MemoryStream]::new()
        try {
            $bitmap.Save($output, [System.Drawing.Imaging.ImageFormat]::Png)
            return [Convert]::ToHexString([Security.Cryptography.SHA256]::HashData($output.ToArray()))
        } finally {
            $output.Dispose()
            $bitmap.Dispose()
        }
    } finally {
        $image.Dispose()
    }
}

foreach ($size in @(16, 32, 48, 64, 128, 256)) {
    $expected = Get-SyncIconDigest $Icon $size
    foreach ($binary in $Executables) {
        if ((Get-SyncIconDigest $binary $size) -ne $expected) {
            throw "Icon mismatch in $binary at $size px"
        }
        Write-Output "Verified $binary icon at $size px"
    }
}
