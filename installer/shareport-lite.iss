#if DecodeVer(Ver) != "6.7.4"
  #error This installer must be built with Inno Setup 6.7.4.
#endif

[Setup]
AppId=SharePortLite.Windows
AppName=云桥lite
AppVersion={#AppVersion}
VersionInfoVersion={#AppVersion}
DefaultDirName={localappdata}\Programs\SharePortLite
DefaultGroupName=云桥lite
DisableDirPage=yes
DisableProgramGroupPage=yes
PrivilegesRequired=lowest
MinVersion=10.0.19045
ArchitecturesAllowed=x64os
ArchitecturesInstallIn64BitMode=x64os
SetupIconFile=..\cmd\shareport-lite\tray_windows.ico
UninstallDisplayIcon={app}\shareport-lite.exe
CloseApplications=no
RestartApplications=no
Compression=lzma2
SolidCompression=yes
WizardStyle=modern

[Files]
Source: "{#AppBinary}"; DestDir: "{app}"; Flags: ignoreversion

[Icons]
Name: "{group}\云桥lite"; Filename: "{app}\shareport-lite.exe"; WorkingDir: "{app}"

[Run]
Filename: "{app}\shareport-lite.exe"; Description: "打开云桥lite"; Flags: nowait postinstall skipifsilent

[Messages]
WelcomeLabel1=欢迎安装云桥lite
WelcomeLabel2=安装完成后，可从开始菜单打开云桥lite，在默认浏览器中使用本机工作台。
FinishedHeadingLabel=云桥lite 安装完成
ButtonNext=下一步(&N) >
ButtonBack=< 上一步(&B)
ButtonInstall=安装(&I)
ButtonFinish=完成(&F)
ButtonCancel=取消

[Code]
function ControlError(const Code: Integer): String;
begin
  case Code of
    2: Result := '请先退出正在运行的旧版云桥lite，再重试。';
    3: Result := '云桥lite 仍在退出，请稍后重试。';
    4: Result := '无法备份本机数据库，请检查本机数据目录权限和剩余空间。';
  else
    Result := '无法检查云桥lite 的运行状态，请稍后重试。';
  end;
end;

function PrepareToInstall(var NeedsRestart: Boolean): String;
var
  Code: Integer;
  Candidate: String;
begin
  Result := '';
  if CompareText(ExpandConstant('{app}'), ExpandConstant('{localappdata}\Programs\SharePortLite')) <> 0 then
  begin
    Result := '请将云桥lite 安装到当前用户的默认应用目录。';
    Exit;
  end;
  ExtractTemporaryFile('shareport-lite.exe');
  Candidate := ExpandConstant('{tmp}\shareport-lite.exe');
  if not Exec(Candidate, 'prepare-install', '', SW_HIDE, ewWaitUntilTerminated, Code) then
    Result := ControlError(1)
  else if Code <> 0 then
    Result := ControlError(Code);
end;

function InitializeUninstall(): Boolean;
var
  Code: Integer;
  Binary: String;
begin
  Binary := ExpandConstant('{app}\shareport-lite.exe');
  Result := True;
  if FileExists(Binary) then
  begin
    if not Exec(Binary, 'shutdown', '', SW_HIDE, ewWaitUntilTerminated, Code) then
      Code := 1;
    Result := Code = 0;
    if not Result and not UninstallSilent then
      MsgBox(ControlError(Code), mbError, MB_OK);
  end;
end;

procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
var
  Command: String;
  Key: String;
begin
  if CurUninstallStep = usPostUninstall then
  begin
    Key := 'Software\Microsoft\Windows\CurrentVersion\Run';
    if RegQueryStringValue(HKCU, Key, 'SharePortLite', Command) and
       (CompareText(Command, '"' + ExpandConstant('{app}\shareport-lite.exe') + '" serve --background') = 0) then
      RegDeleteValue(HKCU, Key, 'SharePortLite');
  end;
end;
