{ lib, buildGo127Module, tailwindcss_4, source ? ./. }:
buildGo127Module {
  pname = "tealfm-piper";
  version = (builtins.fromJSON (builtins.readFile (source + "/package.json"))).version;

  src = source;

  vendorHash = "sha256-uMDAPGy+C050sBYY2HAABYv4/sF06253p3jITFS44Wc=";

  nativeBuildInputs = [ tailwindcss_4 ];

  env.CGO_ENABLED = 1;

  subPackages = [ "cmd" ];

  ldflags = [
    "-s"
    "-w"
  ];

  preBuild = ''
    tailwindcss -i ./pages/static/base.css -o ./pages/static/main.css -m
  '';

  postInstall = ''
    mv $out/bin/cmd $out/bin/piper
  '';

  meta = with lib; {
    description = "Music scrobbler service for teal.fm";
    homepage = "https://github.com/teal-fm/piper";
    license = licenses.mit;
    maintainers = with maintainers; [ ptdewey ];
    mainProgram = "piper";
  };
}
