@echo off
powershell -NoProfile -Command "$n=0; 48099..48114 | ForEach-Object { try { Invoke-RestMethod -Method Post -Uri ('http://127.0.0.1:' + $_ + '/api/shutdown') -TimeoutSec 1 | Out-Null; Write-Host ('Stopped Studio server on port ' + $_); $n++ } catch {} }; if ($n -eq 0) { Write-Host 'No Studio server running.' }"
