@echo off
setlocal EnableExtensions EnableDelayedExpansion
chcp 936 >nul

rem ============================================================
rem   GhStash 一键编译与自检脚本（Windows 批处理，GBK 编码）
rem   用法：
rem     build.cmd            编译发布版到 dist\ghstash.exe（默认）
rem     build.cmd build      编译发布版
rem     build.cmd test       运行全部离线单元测试与离屏 UI 布局测试
rem     build.cmd vet        运行 go vet 与 viva vet 静态检查
rem     build.cmd selftest   编译并运行真窗自动化自测
rem     build.cmd all        依次执行 vet + test + build + selftest
rem     build.cmd clean      清理 dist 与本地 .cache 临时编译缓存
rem ============================================================

cd /d "%~dp0"
set "SCRIPT_DIR=%~dp0"
set "ACTION=%~1"
if "%ACTION%"=="" set "ACTION=build"
set "HAS_ARG=0"
if not "%~1"=="" set "HAS_ARG=1"

if /i "%ACTION%"=="clean" goto :ACTION_CLEAN

where go >nul 2>nul
if errorlevel 1 (
    echo [错误] 未找到 go 命令，请先安装 Go 1.27 或更高版本并加入 PATH。
    goto :FAIL
)

rem 纯 Go 构建（CGO_ENABLED=0），不依赖 cgo / gcc。
rem 统一使用项目目录下的 .cache 作为 GOCACHE / GOTMPDIR / TEMP / TMP，
rem 保证缓存与测试临时文件都落在同一块本地 NTFS 磁盘上，不受外部 TEMP 指向网络盘/虚拟盘影响。
set "CGO_ENABLED=0"
set "GOCACHE=%SCRIPT_DIR%.cache\go-build"
set "GOTMPDIR=%SCRIPT_DIR%.cache\gotmp"
set "TEMP=%SCRIPT_DIR%.cache\temp"
set "TMP=%SCRIPT_DIR%.cache\temp"
if not exist "%GOCACHE%" mkdir "%GOCACHE%"
if not exist "%GOTMPDIR%" mkdir "%GOTMPDIR%"
if not exist "%TEMP%" mkdir "%TEMP%"

if /i "%ACTION%"=="vet" goto :RUN_VET
if /i "%ACTION%"=="test" goto :RUN_TEST
if /i "%ACTION%"=="build" goto :RUN_BUILD
if /i "%ACTION%"=="selftest" goto :RUN_SELFTEST
if /i "%ACTION%"=="all" goto :RUN_ALL

echo [错误] 未知参数：%ACTION%
echo 支持的参数：build ^| test ^| vet ^| selftest ^| all ^| clean
goto :FAIL

:RUN_ALL
call :DoVet
if errorlevel 1 goto :FAIL
call :DoTest
if errorlevel 1 goto :FAIL
call :DoBuild
if errorlevel 1 goto :FAIL
call :DoSelfTest
if errorlevel 1 goto :FAIL
goto :OK

:RUN_VET
call :DoVet
if errorlevel 1 goto :FAIL
goto :OK

:RUN_TEST
call :DoTest
if errorlevel 1 goto :FAIL
goto :OK

:RUN_BUILD
call :DoBuild
if errorlevel 1 goto :FAIL
goto :OK

:RUN_SELFTEST
call :DoBuild
if errorlevel 1 goto :FAIL
call :DoSelfTest
if errorlevel 1 goto :FAIL
goto :OK

:DoVet
echo.
echo [1/2] 静态检查 go vet ...
go vet ./...
if errorlevel 1 exit /b 1
echo [2/2] Viva 规则检查 go tool viva vet ...
go tool viva vet ./...
if errorlevel 1 exit /b 1
exit /b 0

:DoTest
echo.
echo [测试] 运行离线单元测试 go test ./... ...
go test -count=1 ./...
if errorlevel 1 exit /b 1
echo [测试] 运行 vivahead 离屏布局与 UI 测试 ...
go test -count=1 -tags vivahead ./...
if errorlevel 1 exit /b 1
exit /b 0

:DoBuild
echo.
echo [编译] go tool viva build -o dist\ghstash.exe ./cmd/ghstash ...
if not exist "dist" mkdir "dist"
go tool viva build -o "dist\ghstash.exe" ./cmd/ghstash
if errorlevel 1 exit /b 1
echo [成功] 已生成：%SCRIPT_DIR%dist\ghstash.exe
exit /b 0

:DoSelfTest
echo.
echo [自测] 运行真窗自测（独立临时数据目录，不污染正式 data）...
if not exist "dist" mkdir "dist"
if exist "dist\selftest-report.json" del /f /q "dist\selftest-report.json"
"%SCRIPT_DIR%dist\ghstash.exe" -selftest -report "%SCRIPT_DIR%dist\selftest-report.json"
if errorlevel 1 (
    echo [失败] 真窗自测未通过，详情见 dist\selftest-report.json
    exit /b 1
)
echo [成功] 真窗自测全部通过：dist\selftest-report.json
exit /b 0

:ACTION_CLEAN
echo [清理] 删除 dist 构建产物与 .cache 本地编译缓存...
if exist "dist" rd /s /q "dist"
if exist ".cache" rd /s /q ".cache"
echo [完成] 清理完毕。
exit /b 0

:OK
echo.
echo ============================================================
echo   全部完成：%ACTION%
echo ============================================================
if "%HAS_ARG%"=="0" pause
endlocal
exit /b 0

:FAIL
echo.
echo ============================================================
echo   执行失败，请查看上方错误信息。
echo ============================================================
if "%HAS_ARG%"=="0" pause
endlocal
exit /b 1
