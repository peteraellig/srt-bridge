# Builds srt_bridge_aac.exe (Opus -> AAC for the WHIP input) with MSVC (Visual Studio 18) into ..\bin.
# Opus (third_party\opus) is built once into a static library under %LOCALAPPDATA%\srt_bridge_whip\obj;
# -RebuildLibs builds it again. The AAC encoder is FFmpeg's, from the ready sound-only build in
# ..\..\third_party\ffmpeg-audio (its DLLs go to ..\bin too).
param([switch]$RebuildLibs, [string]$Exe = '')
$ErrorActionPreference = 'Stop'
$vs = 'C:\Program Files\Microsoft Visual Studio\18\Community'
$vcvars = Join-Path $vs 'VC\Auxiliary\Build\vcvars64.bat'
$cmake = Join-Path $vs 'Common7\IDE\CommonExtensions\Microsoft\CMake\CMake\bin\cmake.exe'
if (-not (Test-Path $vcvars)) { throw "vcvars64.bat not found: $vcvars" }
if (-not (Test-Path $cmake)) { throw "cmake.exe of Visual Studio not found: $cmake" }
$src = $PSScriptRoot
$ff = Join-Path (Split-Path (Split-Path $src -Parent) -Parent) 'third_party\ffmpeg-audio'
$opus = Join-Path $src 'third_party\opus'
$bin = Join-Path (Split-Path $src -Parent) 'bin'
$obj = Join-Path $env:LOCALAPPDATA 'srt_bridge_whip\obj'
$opusBuild = Join-Path $obj 'opus'
$opusLib = Join-Path $opusBuild 'Release\opus.lib'
New-Item -ItemType Directory -Force $bin, $obj | Out-Null
# vcvars64 asks for vswhere.exe, which is not there; the message is harmless and is kept out of the output.
$env_ = "`"$vcvars`" >nul 2>nul"

if ($RebuildLibs -or -not (Test-Path $opusLib)) {
    if (Test-Path $opusBuild) { Remove-Item -Recurse -Force $opusBuild }
    & $cmake -S $opus -B $opusBuild -G 'Visual Studio 18 2026' -A x64 -DOPUS_STATIC_RUNTIME=ON -DOPUS_BUILD_PROGRAMS=OFF -DOPUS_BUILD_TESTING=OFF -DOPUS_DRED=OFF -DOPUS_OSCE=OFF -DBUILD_SHARED_LIBS=OFF *> (Join-Path $obj 'opus-configure.log')
    if ($LASTEXITCODE -ne 0) { throw "opus configure failed, see $obj\opus-configure.log" }
    & $cmake --build $opusBuild --config Release --target opus *> (Join-Path $obj 'opus-build.log')
    if ($LASTEXITCODE -ne 0) { throw "opus build failed, see $obj\opus-build.log" }
}

if (-not $Exe) { $Exe = Join-Path $bin 'srt_bridge_aac.exe' }
$cl = "cl /nologo /std:c++20 /O2 /EHsc /W3 /utf-8 /MT /DNOMINMAX /I`"$ff\include`" /I`"$opus\include`" /Fo`"$obj\\`" /Fe`"$Exe`" `"$src\aac.cpp`" /link `"$ff\lib\avcodec.lib`" `"$ff\lib\avutil.lib`" `"$opusLib`""
cmd /c "$env_ && $cl"
if ($LASTEXITCODE -ne 0) { throw 'compile failed' }
# Only when they differ: a running converter holds the DLLs open.
foreach ($file in "$ff\bin\avcodec-62.dll", "$ff\bin\avutil-60.dll") {
    $from = Get-Item $file; $to = Join-Path $bin $from.Name
    if (-not (Test-Path $to) -or (Get-Item $to).Length -ne $from.Length -or (Get-Item $to).LastWriteTime -ne $from.LastWriteTime) { Copy-Item $from.FullName $bin -Force }
}
Get-Item $Exe | Select-Object Name, Length, LastWriteTime
