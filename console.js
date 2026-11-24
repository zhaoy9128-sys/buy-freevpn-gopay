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
