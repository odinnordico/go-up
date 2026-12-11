# go-up

[![Licencia](https://img.shields.io/badge/Licencia-Apache_2.0-blue.svg)](LICENSE)
[![Versión de Go](https://img.shields.io/badge/Go-1.27-00ADD8.svg)](go.mod)

[English](README.md) | **Español (Latinoamérica)**

> **Estado del proyecto:** El CLI está implementado: `check`, el flujo de instalación y actualización, `version` y el autocompletado del shell, en inglés y en español latinoamericano. El empaquetado de las versiones está en curso y aún no se ha publicado ninguna, por lo que, por ahora, instale `go-up` con `go install`. Consulte el [Plan de Implementación](docs/PLAN.md), el [Diseño Técnico](docs/DESIGN.md) y la [Especificación del CLI](docs/CLI.md) (documentos técnicos en inglés).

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

## Instalación

### Mediante Go

```bash
go install github.com/odinnordico/go-up@latest
```

Luego `go-up version` muestra la versión del módulo. El commit y la fecha aparecen como `desconocido`: un módulo que descarga `go install` no incluye datos del control de versiones, que la herramienta de Go necesita para registrarlos. Los binarios de cada versión publicada incluyen los tres.

### Binarios y paquetes precompilados

Cada versión publicada en la página de [Releases](https://github.com/odinnordico/go-up/releases) ofrece, para `amd64` y `arm64`, los archivos siguientes y un `checksums.txt` con sus sumas SHA-256. Los archivos comprimidos incluyen además `LICENSE`, ambos README y `THIRD_PARTY_NOTICES.txt` (las licencias de los módulos de Go incluidos).

| Plataforma | Archivos | Instalación |
| :--- | :--- | :--- |
| **Linux** | `go-up_<versión>_linux_<arq>.tar.gz`, `.deb`, `.rpm`, `.apk` | `sudo dpkg -i go-up_<versión>_linux_amd64.deb`<br>`sudo dnf install ./go-up_<versión>_linux_amd64.rpm`<br>`sudo apk add --allow-untrusted go-up_<versión>_linux_amd64.apk` |
| **macOS** | `go-up_<versión>_darwin_<arq>.tar.gz`, `go-up-<versión>-darwin-<arq>.pkg`, cask de Homebrew | `brew install --cask odinnordico/tap/go-up`<br>`sudo installer -pkg go-up-<versión>-darwin-arm64.pkg -target /` |
| **Windows** | `go-up_<versión>_windows_<arq>.zip`, `go-up-<versión>-windows-<arq>.msi`, manifiesto de Scoop | `scoop bucket add odinnordico https://github.com/odinnordico/scoop-bucket`<br>`scoop install odinnordico/go-up`<br>`msiexec /i go-up-<versión>-windows-amd64.msi /qn` (como administrador) |

Los paquetes de Linux instalan `go-up` en `/usr/bin/go-up`. El `.pkg` de macOS lo instala en `/usr/local/bin/go-up`: `arm64` es para Apple silicon y `amd64` para Mac con procesador Intel, y cada uno rechaza el otro tipo de Mac. No incluye desinstalador; elimínelo con `sudo rm /usr/local/bin/go-up && sudo pkgutil --forget io.github.odinnordico.go-up` ([detalles](packaging/macos/README.md), en inglés). El `.msi` de Windows lo instala para todos los usuarios en `%ProgramFiles%\go-up` y agrega esa carpeta al `PATH` del sistema, por lo que solicita permisos de administrador (Windows muestra un editor desconocido) y una terminal abierta después encuentra `go-up`. Use el paquete de su procesador: `amd64` para Windows x64 y `arm64` para Windows ARM64 (Windows x64 rechaza el de `arm64`). Instalar una versión posterior lo actualiza. Para eliminarlo, use Configuración → Aplicaciones → Aplicaciones instaladas, o `msiexec /x go-up-<versión>-windows-amd64.msi` ([detalles](packaging/windows/README.md), en inglés). Los instaladores se compilan, se instalan y se desinstalan en un Mac y en una máquina Windows de cada arquitectura con cada cambio que llega a `main`, y se adjuntan a cada versión publicada. El repositorio incluye una [plantilla del manifiesto de Winget](packaging/winget/README.md) (en inglés).

Verifique la descarga antes de ejecutarla:

```bash
sha256sum -c checksums.txt --ignore-missing    # macOS: shasum -a 256 -c checksums.txt --ignore-missing
```

> **Nota:** Ningún artefacto de `go-up` cuenta con firma de código, y los paquetes de Linux no están firmados:
>
> - **macOS:** Gatekeeper puede impedir su ejecución; elimine el atributo de cuarentena con `xattr -d com.apple.quarantine ./go-up`. Para el `.pkg`, en Configuración del Sistema (*System Settings*) → Privacidad y seguridad, elija la opción de abrirlo de todos modos (*Open Anyway*), o instálelo con `sudo installer` como se indica arriba.
> - **Windows:** SmartScreen puede mostrar una advertencia; elija *Más información* → *Ejecutar de todas formas*. La solicitud de permisos de administrador del `.msi` muestra un editor desconocido.
> - **Linux:** `rpm -i` requiere `--nosignature` y `apk add` requiere `--allow-untrusted`; `dnf install` y `dpkg -i` aceptan los paquetes tal como están.
>
> Para evitar todo esto, compílelo desde el código fuente con `go install`.

---

## Uso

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

# Instalar Go en el GOROOT que usted elija (modo de archivo)
go-up --goroot "$HOME/go-sdk"

# Mostrar la versión de go-up, su commit y la fecha del commit
go-up version

# Mostrar el script de autocompletado del shell (bash, zsh, fish, powershell)
go-up completion zsh
```

`go-up` nunca modifica una instalación que administra un gestor de paquetes o de versiones: en su lugar, muestra el comando del gestor. Sin `--yes`, solicita confirmación antes de cualquier cambio; cuando no puede solicitarla (sin terminal o con `--json`), falla con `confirmation_required`.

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

### Códigos de salida

| Código | Significado |
| :---: | :--- |
| `0` | Éxito: Go está actualizado o se instaló o actualizó, `check` terminó correctamente, o usted rechazó la confirmación. |
| `1` | Error (consulte los códigos de error más abajo). |
| `2` | Hay una instalación o actualización disponible (solo con `check` y `--exit-code`). |

```bash
go-up check --exit-code; status=$?   # 0: actualizado, 2: actualización disponible, 1: error
```

### Salida JSON

Con `--json`, la salida estándar contiene exactamente un documento JSON y todo lo demás va a la salida de errores: el estado de la verificación (`go-up check --json`), el resultado de la instalación (`go-up --yes --json`, con un `status` como `installed`, `updated` o `up_to_date`), la versión (`go-up version --json`) o, si ocurre un fallo, un error con un `code` estable:

```json
{
  "status": "error",
  "code": "package_manager_managed",
  "message": "Se detectó que Go fue instalado mediante brew (/opt/homebrew/bin/go). ..."
}
```

Para consultar la especificación completa, con cada campo y código de error, revise [docs/CLI.md](docs/CLI.md).

---

## Matriz de plataformas soportadas (v1)

| Sistema operativo | Arquitecturas | Detección de instalación existente | Modo predeterminado en instalación nueva |
| :--- | :--- | :--- | :--- |
| **Linux** | `amd64`, `arm64` | Archivo (`GOROOT`), `apt`, `dnf`, `zypper`, `pacman`, `apk`, `snap`, `brew`, gestores de versiones | Archivo (`.tar.gz`) en `/usr/local/go` |
| **macOS** | `amd64`, `arm64` | `.pkg` oficial (`pkgutil`), Archivo, `brew`, `macports`, gestores de versiones | Instalador (`.pkg`) |
| **Windows** | `amd64`, `arm64` | `.msi` oficial, Archivo (`.zip`), `scoop`, `chocolatey`, gestores de versiones | Instalador (`.msi`) |

`go-up` instala la compilación de Go para la arquitectura de la máquina, no la del binario de `go-up`: un `go-up` `amd64` que se ejecuta con Rosetta 2 en Apple silicon, o con la emulación de x64 en Windows ARM, instala Go `arm64`. Elija el paquete de `go-up` de su procesador, que se ejecuta sin emulación. `go-up version` informa la arquitectura para la que se compiló el binario y `go-up check`, aquella para la que instala.

En Windows ARM, los paquetes `.msi` oficiales de Go para `amd64` y `arm64` tienen códigos de actualización distintos, por lo que instalar uno no reemplaza al otro. Si cambia la arquitectura de Go, desinstale primero el `.msi` de Go de la otra arquitectura, o quedarán dos productos de Go registrados. `go-up` no lo hace por usted.

---

## Documentación

- [Plan de implementación y publicación](docs/PLAN.md) (en inglés)
- [Documento de diseño técnico](docs/DESIGN.md) (en inglés)
- [Especificación de CLI y localización](docs/CLI.md) (en inglés)

---

## Licencia

Distribuido bajo la [Licencia Apache, Versión 2.0](LICENSE).
