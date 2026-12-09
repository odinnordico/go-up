# go-up

[![Licencia](https://img.shields.io/badge/Licencia-Apache_2.0-blue.svg)](LICENSE)
[![Versión de Go](https://img.shields.io/badge/Go-1.27-00ADD8.svg)](go.mod)

[English](README.md) | **Español (Latinoamérica)**

> **Estado del proyecto:** La base está construida (fase 1: estructura del proyecto, configuración de CI y localización). La funcionalidad de actualización e instalación de Go **aún no está implementada**. Consulte el [Plan de Implementación](docs/PLAN.md), el [Diseño Técnico](docs/DESIGN.md) y la [Especificación del CLI](docs/CLI.md) (documentos técnicos en inglés).

`go-up` es una herramienta de línea de comandos multiplataforma escrita en Go que consulta el sitio oficial de Go (`go.dev/dl/?mode=json`), inspecciona la instalación local de Go, solicita confirmación al usuario, verifica la suma SHA-256 y actualiza (o instala) Go respetando el modo local detectado—ya sea mediante extracción de archivos o ejecutando el instalador nativo del sistema operativo.

---

## Características

- **Detección oficial de versiones:** Consulta `https://go.dev/dl/?mode=json` para obtener la última versión estable de Go (o una versión específica mediante `--go-version`).
- **Detección inteligente del entorno local:**
  - Distingue entre instalaciones basadas en archivos (`GOROOT`) e instalaciones nativas con instalador en macOS (`.pkg`) y Windows (`.msi`).
  - Detecta gestores de paquetes y de versiones (`apt`, `dnf`, `zypper`, `pacman`, `apk`, `snap`, `brew`, `macports`, `nix`, `scoop`, `chocolatey`, `mise`, `asdf`, `gvm`, `goenv`, entre otros), sugiere su comando de actualización y **nunca modifica** lo que ellos administran.
  - Permite realizar una **instalación desde cero** cuando Go aún no está instalado en el sistema.
- **Ejecución segura y limpia:**
  - Verificación obligatoria de suma criptográfica SHA-256 sobre HTTPS.
  - Extracción en carpeta intermedia con respaldo y reversión automática de `GOROOT` si falla una actualización basada en archivos (el instalador `.pkg` de macOS no permite reversión).
  - Nunca instala una versión anterior, salvo que usted la solicite con `--go-version`.
  - Usa `sudo` solo para el paso de instalación, nunca para las descargas.
  - Nunca modifica archivos de perfil del shell (`~/.bashrc`, `~/.zshrc`) ni el registro `PATH` de Windows; muestra instrucciones claras y advierte si otro binario `go` previo en `PATH` oculta la nueva instalación.
  - Elimina las descargas, carpetas temporales y respaldos al finalizar (se conserva el respaldo si es necesario para recuperar la instalación).
- **Modos de instalador nativo:** Abre el instalador gráfico interactivo de forma predeterminada en macOS (`.pkg`) y Windows (`.msi`), o lo ejecuta en modo desatendido mediante `--silent` / `--unattended`.
- **CLI bilingüe:** Soporte completo en **inglés (`en`)** y **español latinoamericano (`es-419`)**, incluyendo ayuda, confirmaciones y mensajes de error.

---

## Instalación planificada

### Mediante Go

```bash
go install github.com/odinnordico/go-up@latest
```

### Binarios y paquetes precompilados (planificados con GoReleaser)

- **Linux:** Archivos `.tar.gz` y paquetes `.deb`, `.rpm` y `.apk` (`amd64`, `arm64`).
- **macOS:** Archivos `.tar.gz`, tap de Homebrew y receta para generar el instalador `.pkg` sin firma (`amd64`, `arm64`).
- **Windows:** Archivos `.zip`, manifiestos para Scoop/Winget y receta para generar el instalador `.msi` sin firma (`amd64`, `arm64`).

> **Nota:** Ningún artefacto de `go-up` cuenta con firma de código. Gatekeeper (macOS) o SmartScreen (Windows) pueden mostrar advertencias al ejecutar binarios o instaladores descargados.

---

## Uso (CLI planificado)

```bash
# Consultar la última versión de Go, pedir confirmación y actualizar/instalar
go-up

# Verificar si hay actualizaciones sin descargar ni instalar
go-up --check
go-up check --json --exit-code

# Actualizar sin confirmación interactiva
go-up --yes

# Ejecutar el instalador .pkg de macOS o .msi de Windows en modo silencioso
go-up --yes --silent

# Instalar, actualizar o regresar a una versión específica de Go
go-up --go-version 1.27.5

# Reinstalar la versión de destino actual
go-up --force

# Forzar salida en español latinoamericano
go-up --lang es-419

# Mostrar el script de autocompletado del shell (bash, zsh, fish, powershell)
go-up completion zsh
```

### Banderas principales

| Bandera | Descripción |
| :--- | :--- |
| `-y`, `--yes` | Omite la confirmación interactiva |
| `-c`, `--check` | Solo verifica si existe una actualización disponible |
| `--go-version <ver>` | Selecciona una versión específica de Go |
| `-m`, `--mode <auto\|archive\|installer>` | Define el modo de instalación |
| `--silent`, `--unattended` | Ejecuta el instalador `.pkg` o `.msi` sin interfaz gráfica |
| `-f`, `--force` | Reinstala la misma versión |
| `-l`, `--lang <en\|es\|es-419>` | Define el idioma del CLI |
| `--goroot <ruta>` | Ruta `GOROOT` personalizada para el modo de archivo |
| `--json` | Emite la salida en formato JSON estructurado |
| `--exit-code` | Devuelve el código de salida `2` cuando `--check` detecta una actualización |
| `--no-elevate` | No utiliza `sudo` |
| `--version` | Muestra la versión de `go-up` |

Para consultar la especificación completa, revise [docs/CLI.md](docs/CLI.md).

---

## Matriz de plataformas soportadas (v1)

| Sistema operativo | Arquitecturas | Detección de instalación existente | Modo predeterminado en instalación nueva |
| :--- | :--- | :--- | :--- |
| **Linux** | `amd64`, `arm64` | Archivo (`GOROOT`), `apt`, `dnf`, `zypper`, `pacman`, `apk`, `snap`, `brew`, gestores de versiones | Archivo (`.tar.gz`) en `/usr/local/go` |
| **macOS** | `amd64`, `arm64` | `.pkg` oficial (`pkgutil`), Archivo, `brew`, `macports`, gestores de versiones | Instalador (`.pkg`) |
| **Windows** | `amd64`, `arm64` | `.msi` oficial, Archivo (`.zip`), `scoop`, `chocolatey`, gestores de versiones | Instalador (`.msi`) |

---

## Documentación

- [Plan de implementación y publicación](docs/PLAN.md) (en inglés)
- [Documento de diseño técnico](docs/DESIGN.md) (en inglés)
- [Especificación de CLI y localización](docs/CLI.md) (en inglés)

---

## Licencia

Distribuido bajo la [Licencia Apache, Versión 2.0](LICENSE).
