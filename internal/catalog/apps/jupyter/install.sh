need_python
say "Installing JupyterLab"
[ -x venv/bin/python ] || python3 -m venv venv
venv/bin/python -m pip install --disable-pip-version-check --no-input --upgrade 'jupyterlab>=4,<5'
