@ECHO OFF
SETLOCAL
SET "DEEJ_ROOT=%~dp0..\..\..\.."
go run github.com/akavel/rsrc@v0.10.2 -arch amd64 -manifest "%DEEJ_ROOT%\pkg\deej\assets\deej.manifest" -ico "%DEEJ_ROOT%\pkg\deej\icon\assets\logo.ico" -o "%DEEJ_ROOT%\pkg\deej\cmd\rsrc_windows_amd64.syso"
IF ERRORLEVEL 1 EXIT /B %ERRORLEVEL%
go run github.com/akavel/rsrc@v0.10.2 -arch 386 -manifest "%DEEJ_ROOT%\pkg\deej\assets\deej.manifest" -ico "%DEEJ_ROOT%\pkg\deej\icon\assets\logo.ico" -o "%DEEJ_ROOT%\pkg\deej\cmd\rsrc_windows_386.syso"
EXIT /B %ERRORLEVEL%
