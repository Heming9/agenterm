# Use the same verified Windows installer as the interactive CMD launcher.
param([AllowEmptyString()][string]$Token, [Parameter(Mandatory=$true)][string]$Base)
$ErrorActionPreference = 'Stop'
$batch = @'
@CMD@
'@
$path = [IO.Path]::Combine([IO.Path]::GetTempPath(), "agenterm-$([guid]::NewGuid()).cmd")
$file = [IO.File]::Open($path, [IO.FileMode]::CreateNew)
try {
    try {
        $bytes = [Text.Encoding]::UTF8.GetBytes($batch)
        $file.Write($bytes, 0, $bytes.Length)
    } finally {
        $file.Dispose()
    }
    & $path $Token $Base
} finally {
    [IO.File]::Delete($path)
}
