{
  description = "ggcode: syntax highlighted code for ggui, with an opt-in tree-sitter engine, without cgo";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixpkgs-unstable";

  outputs =
    { self, nixpkgs }:
    let
      inherit (nixpkgs) lib;

      forAllSystems =
        f:
        lib.genAttrs [
          "x86_64-linux"
          "aarch64-linux"
          "aarch64-darwin"
        ] (system: f nixpkgs.legacyPackages.${system});

      # What a ggui window opens at run time through purego, by name. Nix
      # has no global library path for those names to resolve in, so the
      # Linux ones are listed here, as ggui's flake lists them.
      runtimeLibraries =
        pkgs:
        lib.optionals pkgs.stdenv.hostPlatform.isLinux (
          with pkgs;
          [
            libGL
            vulkan-loader
            wayland
            libxkbcommon
            libx11
            libxcursor
            libxext
            libxi
            libxinerama
            libxrandr
            libxrender
          ]
        );

      # The module, built and tested whole. It is a library, so this is a
      # check and not a package.
      ggcode =
        pkgs:
        # The Go that go.mod names.
        pkgs.buildGo127Module {
          pname = "ggcode";
          version = "0-unstable-${
            lib.concatStringsSep "-" [
              (lib.substring 0 4 self.lastModifiedDate)
              (lib.substring 4 2 self.lastModifiedDate)
              (lib.substring 6 2 self.lastModifiedDate)
            ]
          }";

          src = lib.fileset.toSource {
            root = ./.;
            fileset = lib.fileset.unions [
              ./go.mod
              ./go.sum
              (lib.fileset.fileFilter (file: file.hasExt "go") ./.)
              ./treesitter/internal/tswasm
              ./treesitter/queries
            ];
          };

          vendorHash = "sha256-gih6BXeU5P87Srxm3zBoHJbAoClvk2jgpFLdknQwwL4=";

          env.CGO_ENABLED = 0;
        };

      # What transpiles the tree-sitter wasm to Go. nixpkgs does not have it,
      # and no release has what treesitter/internal/tswasm was generated
      # with: this is the commit after v0.9.1 that was.
      wasm2go =
        pkgs:
        pkgs.buildGo127Module {
          pname = "wasm2go";
          version = "0.9.1-unstable-2026-12-29";

          src = pkgs.fetchFromGitHub {
            owner = "goccy";
            repo = "wasm2go";
            rev = "735abb92c193f507a0825d3d2f32bca4d1ba04ae";
            hash = "sha256-/P8qOiWOEYP3/tjGn9eJUIsYhkB/6RTUsN9bMly3Htk=";
          };

          vendorHash = "sha256-lRqXK237ltDt+sfhkxyCBsGR+tVbv8xvQenriuadn5I=";

          subPackages = [ "cmd/wasm2go" ];

          # Upstream's CI runs them.
          doCheck = false;

          meta.mainProgram = "wasm2go";
        };
    in
    {
      # `nix flake check` builds the module and runs its tests.
      checks = forAllSystems (pkgs: {
        default = ggcode pkgs;
      });

      devShells = forAllSystems (pkgs: {
        default = pkgs.mkShell {
          packages = with pkgs; [
            # The version go.mod names.
            go_1_27
            gopls
            # staticcheck.
            go-tools
          ];

          # What ggui draws with: the binaries go builds have no run path,
          # so the shell lends them the libraries.
          LD_LIBRARY_PATH = lib.makeLibraryPath (runtimeLibraries pkgs);
        };

        # `nix develop .#build`: what treesitter/internal/tsgen/build.sh
        # (go generate ./treesitter) runs.
        build = pkgs.mkShell {
          packages = with pkgs; [
            go_1_27
            zig
            python3
            curl
            (wasm2go pkgs)
          ];

          # wasm2go builds for both amd64 and arm64 as it goes, and the
          # shell's C compiler has only the one.
          env.CGO_ENABLED = 0;
        };
      });

      formatter = forAllSystems (pkgs: pkgs.nixfmt);
    };
}
