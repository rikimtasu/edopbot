@echo off
setlocal
cd /d "%~dp0"

set DECK=%~1
if "%DECK%"=="" set DECK=.\decks\elfnote_ocg_opt.ydk

set PASS=%~2

echo ============================================================
echo  EDOPBot - Standalone Offline EDOPro Bot
echo ============================================================
echo  1. Open EDOPro Client -^> LAN -^> Host (Port 7911)
echo  2. Select your deck in EDOPro and click Ready / Start
echo  Deck: %DECK%
echo ============================================================
echo.

.\bin\edopbot.exe -host 127.0.0.1 -port 7911 -pass "%PASS%" -deck "%DECK%" -wait -loop -rematch
pause
