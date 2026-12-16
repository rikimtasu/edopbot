@echo off
setlocal
cd /d "%~dp0"
echo Updating latest TCG, OCG, and Master Duel banlists + meta deck-types...
.\bin\deckopt.exe -update-meta
pause
