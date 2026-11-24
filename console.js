const passwordToggle = document.querySelector('[data-password-toggle]');
if (passwordToggle) {
  const password = document.getElementById(passwordToggle.getAttribute('aria-controls'));
  passwordToggle.hidden = false;
  passwordToggle.addEventListener('click', () => {
    const show = password.type === 'password';
    password.type = show ? 'text' : 'password';
    passwordToggle.textContent = show ? '隐藏密码' : '显示密码';
  });
}

const navLinks = document.querySelectorAll('.sidebar nav a');
if (navLinks.length) {
  function selectSection() {
    const section = location.hash || '#overview';
    for (const link of navLinks) {
      if (link.hash === section) link.setAttribute('aria-current', 'location');
      else link.removeAttribute('aria-current');
    }
  }
  addEventListener('hashchange', selectSection);
  selectSection();
}
