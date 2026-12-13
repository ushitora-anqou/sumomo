{
  description = "Sumomo — LibreTranslate-compatible API server backed by plamo-3-translate on llama.cpp";

  inputs = {
    nixpkgs.url = "https://channels.nixos.org/nixpkgs-unstable/nixexprs.tar.zst";
    # go2nix builds the Go server without a lockfile: the module hashes
    # come from go.sum, so a change of go.mod or go.sum alone (a Dependabot
    # update) builds without a vendorHash to update. Its default builder
    # needs the go2nix Nix plugin loaded into the evaluator; see
    # `go2nix-nix-plugin` in packages and the devShell below.
    go2nix = {
      url = "github:numtide/go2nix";
      inputs.nixpkgs.follows = "nixpkgs";
    };
  };

  outputs = { self, nixpkgs, go2nix }:
    let
      # Every output exists for both server architectures so that
      # `nix build .#sumomo-image` resolves to the current machine's
      # native system. CI uses this to build the arm64 image natively on
      # arm64 runners (no cross-compilation, no emulation).
      systems = [ "x86_64-linux" "aarch64-linux" ];
      forAllSystems = f: nixpkgs.lib.genAttrs systems (system: f system nixpkgs.legacyPackages.${system});

      # The go2nix Go environment of one system: it compiles the Go
      # standard library once and hands buildGoApplication the module set
      # that the Nix plugin resolves from go.sum. CGO stays off in the
      # scope and in the build below: a stdlib that ships runtime/cgo
      # makes the linker pick the external linker, which turns the binary
      # dynamically linked against the Nix glibc; `0` keeps it static, as
      # the previous buildGoModule build had it.
      goEnvFor = system: pkgs: go2nix.lib.mkGoEnv {
        inherit (pkgs) go callPackage;
        go2nix = go2nix.packages.${system}.go2nix;
        goEnv = { CGO_ENABLED = "0"; };
      };

      # The Nix version of the running evaluator, e.g. "2.34.9" -> major
      # 2, minor 34 (both as strings; nixVersions attributes are named
      # like nix_2_34).
      evaluatorVersion = nixpkgs.lib.splitVersion builtins.nixVersion;
      evaluatorMajor = builtins.head evaluatorVersion;
      evaluatorMinor = builtins.elemAt evaluatorVersion 1;

      # Build the Go server for the given (native) system.
      # "go install" names the binary after the module path's last
      # component, which is already "sumomo". From Nix 2.35 the evaluator
      # hands flake sources to Nix expressions as lazy trees: `toString
      # ./server` yields a virtual store path that does not exist on
      # disk until something realizes it, and the go2nix plugin runs
      # `go list` inside src while the flake evaluates. copyPathToStore
      # forces the copy exactly there (2.34 and older already materialize
      # the source at eval time); it makes `nix flake check --no-build`
      # realize the copy, so CI pins Nix 2.34.9 where the branch is not
      # taken and the check stays build-free.
      sumomoSrc =
        if nixpkgs.lib.versionAtLeast builtins.nixVersion "2.35"
        then pkgs': pkgs'.copyPathToStore ./server
        else pkgs': ./server;

      sumomoFor = system: pkgs: (goEnvFor system pkgs).buildGoApplication {
        pname = "sumomo";
        version = "0.0.1";
        src = sumomoSrc pkgs;
        CGO_ENABLED = 0;
      };

      # The go2nix Nix plugin registers `builtins.resolveGoPackages` through
      # the evaluator's C++ API, so it must be built against the same Nix
      # version as the evaluator that loads it (an ABI mismatch crashes the
      # evaluator). go2nix's package pins nixVersions.nix_2_34, so rebind
      # that attribute to the running evaluator's version; when nixpkgs
      # does not carry it yet, the pinned 2.34 plugin is the fallback
      # (CI installs exactly that Nix, see .github/workflows). Note that
      # `nix build` serves flake evaluations from the eval cache without
      # regard for the evaluator version: after switching Nix on one
      # machine, a cached plugin path of the other version can surface
      # (the load then fails loudly); touch the tree to re-evaluate.
      pluginFor = system: pkgs:
        let
          evaluatorNix = "nix_${evaluatorMajor}_${evaluatorMinor}";
          matched = pkgs.nixVersions.${evaluatorNix} or pkgs.nixVersions.nix_2_34;
        in
        pkgs.callPackage "${go2nix}/packages/go2nix-nix-plugin/default.nix" {
          pkgs = pkgs // {
            nixVersions = pkgs.nixVersions // { nix_2_34 = matched; };
          };
        };

      # OCI image wrapping the server and llama.cpp. The GGUF model is NOT
      # baked in; mount it at /models and pass --model /models/<file>.gguf.
      # imageName/imageTag are read by the release workflow via
      # `nix eval` to name the pushed image.
      sumomoImageFor = tag: p: server: p.dockerTools.buildImage {
        name = "ghcr.io/ushitora-anqou/sumomo";
        inherit tag;
        copyToRoot = p.buildEnv {
          name = "sumomo-image-root";
          paths = [
            server
            p.llama-cpp
            # CA roots so the server can auto-download the model from
            # Hugging Face over HTTPS.
            p.cacert
          ];
          pathsToLink = [ "/bin" "/etc/ssl/certs" ];
        };
        # Writable /tmp for llama-server logs.
        extraCommands = ''
          mkdir -p tmp
          chmod 1777 tmp
        '';
        config = {
          # Run as root so the server can write the auto-downloaded model
          # into bind-mounted directories (e.g. -v "$PWD/models:/models").
          Entrypoint = [ "/bin/sumomo" ];
          Env = [
            "LLAMA_SERVER_BIN=/bin/llama-server"
            "SSL_CERT_FILE=/etc/ssl/certs/ca-bundle.crt"
          ];
        };
      };

      pythonEnvFor = p: p.python313.withPackages (ps: with ps; [
        requests
      ]);
    in
    {
      devShells = forAllSystems (system: pkgs: {
        # Development shell, loaded via direnv (`use flake` in .envrc).
        # Contains everything the Make targets need, including the E2E
        # tooling (kind/kubectl/helm), so the Makefile can run commands
        # directly without wrapping them in `nix develop`.
        default = pkgs.mkShell {
          packages = [
            (pythonEnvFor pkgs)
            pkgs.go
            pkgs.golangci-lint
            pkgs.llama-cpp
            pkgs.kind
            pkgs.kubectl
            pkgs.kubernetes-helm
            pkgs.jq
            pkgs.curl
            pkgs.openssl
            # The go2nix Nix plugin, which the shellHook below loads into
            # the evaluator of every nix command run in this shell.
            (pluginFor system pkgs)
          ];
          shellHook = ''
            # A lockfile-free go2nix build resolves the module hashes from
            # go.sum with `builtins.resolveGoPackages`, which the Nix plugin
            # of go2nix-nix-plugin provides. The evaluator loads it from the
            # `plugin-files` setting: append that line to NIX_CONFIG, keeping
            # whatever the caller already had there, so that `nix build
            # .#sumomo` works in this shell. Outside of it, pass
            # `--option plugin-files <path>` (see the Makefile).
            export NIX_CONFIG="''${NIX_CONFIG:+$NIX_CONFIG$'\n'}plugin-files = ${pluginFor system pkgs}/lib/nix/plugins/libgo2nix_plugin.so"
          '';
        };
      });

      packages = forAllSystems (system: pkgs:
        let
          sumomo = sumomoFor system pkgs;
        in
        {
          inherit sumomo;
          sumomo-image = sumomoImageFor "latest" pkgs sumomo;
          # The go2nix Nix plugin, so that the Makefile and the CI
          # workflows can load it with `--option plugin-files` outside the
          # dev shell.
          go2nix-nix-plugin = pluginFor system pkgs;
          default = sumomo;
        });

      apps = forAllSystems (system: pkgs:
        let
          sumomoDrv = sumomoFor system pkgs;
        in
        rec {
          # Main: the LibreTranslate-compatible server.
          # nix run .#sumomo [-- --listen 127.0.0.1:5000]
          sumomo = {
            type = "app";
            meta.description = "LibreTranslate-compatible API server (sumomo)";
            program = "${pkgs.writeShellScript "run-sumomo" ''
              export LLAMA_SERVER_BIN="${pkgs.llama-cpp}/bin/llama-server"
              exec ${sumomoDrv}/bin/sumomo "$@"
            ''}";
          };

          # Sub: helper scripts.
          # nix run .#download-model [-- --quant Q4_K_M]
          download-model = {
            type = "app";
            meta.description = "Download the official plamo-3-translate-0.8b GGUF";
            program = "${pkgs.writeShellScript "sumomo-download-model" ''
              exec ${pythonEnvFor pkgs}/bin/python ${self}/scripts/download_model.py "$@"
            ''}";
          };

          # nix run .#translate -- --target-lang en "こんにちは"
          translate = {
            type = "app";
            meta.description = "Translate text from the command line";
            program = "${pkgs.writeShellScript "sumomo-translate" ''
              export LLAMA_SERVER_BIN="${pkgs.llama-cpp}/bin/llama-server"
              exec ${pythonEnvFor pkgs}/bin/python ${self}/scripts/translate.py "$@"
            ''}";
          };
        });
    };
}
