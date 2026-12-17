@echo off
setlocal DisableDelayedExpansion
if "%~1"=="run" goto :main
rem UTF-8 (no BOM), CRLF. Keep the lines above ":main" ASCII only.
rem cmd.exe breaks multibyte lines if the code page changes while it reads the file,
rem so switch to UTF-8 first and reopen this file in a new cmd.exe.
for /f "tokens=2 delims=:" %%a in ('chcp') do set "CP=%%a"
set "SELF=%~f0"
chcp 65001 >nul
cmd /d /v:on /s /c ""!SELF!" run"
set "RC=%errorlevel%"
chcp %CP% >nul
exit /b %RC%

:main
set "REPO=%~dp0"
set "OUT=%~dp0setup.bat"
set "BANG=!"
rem setup.bat を作る。パスの中の % は、batの中で変数として読まれないように %% にする。
rem 遅延展開にするので、書き出す ! は !BANG! と書く。
setlocal EnableDelayedExpansion
(
  echo @echo off
  echo setlocal DisableDelayedExpansion
  echo if "%%~1"=="run" goto :main
  echo for /f "tokens=2 delims=:" %%%%a in ^('chcp'^) do set "CP=%%%%a"
  echo set "SELF=%%~f0"
  echo chcp 65001 ^>nul
  echo cmd /d /v:on /s /c ""!BANG!SELF!BANG!" run"
  echo set "RC=%%errorlevel%%"
  echo chcp %%CP%% ^>nul
  echo exit /b %%RC%%
  echo.
  echo :main
  echo rem gen_setup.bat が作ったファイル。リポジトリを移したら作り直す。
  echo set "DEST=%%~dp0"
  echo set "REPO=!REPO:%%=%%%%!"
  echo set "RC=1"
  echo.
  echo echo ビルドしています...
  echo pushd "%%REPO%%" ^|^| goto :fail
  echo call make build ^|^| goto :fail
  echo.
  echo copy /b /y "bin\go-claude-front.exe" "%%DEST%%go-claude-front.exe" ^|^| goto :copyfail
  echo if exist "%%DEST%%config.yaml" goto :ok
  echo copy /b "config.example.yaml" "%%DEST%%config.yaml" ^|^| goto :fail
  echo.
  echo :ok
  echo set "RC=0"
  echo echo.
  echo echo 完了しました: "%%DEST%%"
  echo goto :end
  echo.
  echo :copyfail
  echo echo.
  echo echo 実行ファイルを上書きできませんでした。アプリを開いているなら、閉じてからやり直してください。
  echo.
  echo :fail
  echo echo.
  echo echo 失敗しました。上の表示を確かめてください。
  echo.
  echo :end
  echo pause
  echo exit /b %%RC%%
) > "!OUT!" || goto :fail
endlocal

echo 作成しました: "%OUT%"
echo 設置したいフォルダへ移して実行してください。
pause
exit /b 0

:fail
echo 失敗しました。setup.bat を作れませんでした。
pause
exit /b 1
