# Compiles PJSIP and its Python part into lib/. A script of its own, so that
# install.sh can keep its output quiet and still stop at the first mistake.
set -eu
cd pj
CFLAGS="-O2 -fPIC" CXXFLAGS="-O2 -fPIC" ./configure --disable-sound --disable-video --disable-upnp \
	--disable-libuuid --disable-speex-aec --disable-libwebrtc --disable-libyuv --disable-sdl --disable-ffmpeg \
	--disable-v4l2 --disable-openh264 --disable-vpx --disable-silk --disable-bcg729 --disable-lyra \
	--disable-opencore-amr --disable-ilbc-codec --disable-gsm-codec --disable-g7221-codec --disable-l16-codec
touch pjlib/include/pj/config_site.h

# It only accepts a certificate with the server's exact name. The web's rule
# also lets *.example.com stand for sip.example.com.
tls=pjsip/src/pjsip/sip_transport_tls.c
cat >name.c <<'C'
static pj_bool_t name_fits(const pj_str_t *name, const pj_str_t *cert)
{
    const char *dot = pj_strchr(name, '.');
    pj_str_t rest, domain;
    if (cert->slen < 3 || cert->ptr[0] != '*' || cert->ptr[1] != '.' || !dot || dot == name->ptr)
        return !pj_stricmp(name, cert);
    rest = pj_str((char*)dot);
    rest.slen = name->slen - (dot - name->ptr);
    domain.ptr = cert->ptr + 1;
    domain.slen = cert->slen - 1;
    return !pj_stricmp(&rest, &domain);
}
C
sed -i -e '/^struct tls_transport;$/r name.c' -e 's/!pj_stricmp(remote_name, /name_fits(remote_name, /' $tls
grep -q 'pj_bool_t name_fits' $tls && grep -q 'name_fits(remote_name, cert_name)' $tls

make -s -j"$(nproc)" lib
cd pjsip-apps/src/swig/python
include="-I../../../../pjlib/include -I../../../../pjlib-util/include -I../../../../pjnath/include
	-I../../../../pjmedia/include -I../../../../pjsip/include"
# shellcheck disable=SC2086
swig $include -w312 -threads -c++ -python -o wrap.cpp ../pjsua2.i
# This file only passes calls along. Optimizing it would take minutes on a phone.
cat >one.mak <<'MAK'
include ../../../../build.mak
_pjsua2.so: wrap.cpp
	$(PJ_CXX) -shared -o $@ $< $(PYTHON) $(PJ_CXXFLAGS) -O0 -w $(PJ_LDXXFLAGS) $(PJ_LDXXLIBS)
MAK
make -f one.mak PYTHON="$(python3-config --includes)" _pjsua2.so
cp _pjsua2.so pjsua2.py "$APP_DIR/lib/"
