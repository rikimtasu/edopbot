@echo off
setlocal
cd /d "%~dp0"
echo Starting Offline Deck Analyzer & GA Optimizer at http://127.0.0.1:8080 ...
start "" http://127.0.0.1:8080
.\bin\deckopt.exe -serve 127.0.0.1:8080 -deck .\decks\starter_warrior.ydk
pause
