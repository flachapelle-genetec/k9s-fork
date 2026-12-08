# k9s fork - k9s with UX improvements
This is a simple fork of k9s with ux improvements and new features

## Install

### Brew (MacOS, Linux)
```
brew tap flachapelle-genetec/k9s-fork https://github.com/flachapelle-genetec/k9s-fork
brew trust flachapelle-genetec/k9s-fork
brew install k9s-fork
```

### Scoop (Windows)
```
scoop install https://raw.githubusercontent.com/flachapelle-genetec/k9s-fork/fork/packaging/scoop/k9s.json
```

## Features
- Remembers the last namespace selected
- Improved default UX Flow: Context -> Namespace -> Workloads. 
- Custom flow configuration via settings
- Improved the log viewer to include all logs by default
- Added log filtering to the log viewer

## New settings
- afterContextView (default: ns): The view that is entered after selecting a context.
- afterNamespaceView (default: workloads): The view that is opened after selecting a namespace
- rememberLastNamespace: saves the last selected namespace per context and highlights it the next time the namespace screen is entered.

## New keybindings: 
- Press & in logs to activate log filtering


